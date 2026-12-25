package kbtools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

type quotaStore interface {
	UpdateSetting(context.Context, string, func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error)
}

// Reserve before contacting the provider. Concurrent sessions, retries and
// restarts share one durable task budget, including unsuccessful attempts.
func reserveWorkerSearch(ctx context.Context, store any, task string) bool {
	st, ok := store.(quotaStore)
	if !ok || task == "" {
		return false
	}
	_, err := st.UpdateSetting(ctx, "assistant.worker_memory_queries."+task, func(raw json.RawMessage) (json.RawMessage, error) {
		var used int
		if len(raw) > 0 && (json.Unmarshal(raw, &used) != nil || used < 1 || used >= 20) {
			return nil, errors.New("worker memory budget unavailable")
		}
		return json.Marshal(used + 1)
	})
	return err == nil
}

// WorkerSearch receives the task and project only from the authenticated fleet
// session. Recheck after the provider call in case the task closed or moved.
func (c *Component) WorkerSearch(store any, authorize func(context.Context) (string, string), logf func(string, ...any)) knowledge.MemorySearch {
	return func(ctx context.Context, query string) ([]assistantwire.KBAgentMatch, string, bool) {
		if len(query) > 256 || !utf8.ValidString(query) || strings.TrimSpace(query) == "" || strings.ContainsAny(query, "<\x00") || privateFactText(query) || c.host.OutwardReader(ctx) {
			return nil, "", false
		}
		start := time.Now()
		ctx, cancel := context.WithTimeout(ctx, semanticSearchTimeout)
		defer cancel()
		task, project := authorize(ctx)
		if task == "" || ctx.Err() != nil {
			return nil, "", false
		}
		e, err := c.host.Knowledge(ctx)
		if err != nil || e == nil || e.Store == nil || !workerProject(e, project) || !reserveWorkerSearch(ctx, store, task) {
			return nil, "", false
		}
		var ids []proto.AssistantEntryID
		defer func() {
			logf("worker memory at=%s task=%q ids=%q elapsed=%s", start.UTC().Format(time.RFC3339Nano), task, ids, time.Since(start))
		}()
		rows, status, limited := c.workerFacts(ctx, e, strings.TrimSpace(query))
		if ctx.Err() != nil {
			return nil, "unavailable", false
		}
		if id, p := authorize(ctx); id != task || p != project || !workerProject(e, p) || ctx.Err() != nil {
			return nil, "", false
		}
		for _, row := range rows {
			ids = append(ids, row.ID)
		}
		return rows, status, limited
	}
}

func workerProject(e *kb.Engine, slug string) bool {
	if slug == "" || kb.SafeID(slug) != slug {
		return false
	}
	p, ok, err := e.Store.ProjectStrict(slug)
	return err == nil && ok && p.Slug == slug && p.Live() && len(p.SensitiveCategories) == 0
}

// Only live owner documents, projects and topics are eligible. In particular
// neither a chat digest nor a person or mail connector can assert visibility.
func workerSource(e *kb.Engine, ref string) bool {
	kind, id, ok := kb.SummarySourceEntity(ref)
	if !ok {
		kind, id, ok = retainedSourceEntity(ref)
	}
	if !ok && kb.SearchPathMatches(ref, "", false) {
		var rest string
		kind, rest, _ = strings.Cut(ref, "/")
		if kind == kb.KindDoc {
			id, ok = strings.CutSuffix(rest, ".json")
		} else {
			id, _, ok = strings.Cut(rest, "/")
		}
	}
	if !ok || id == "" || kb.SafeID(id) != id {
		return false
	}
	switch kind {
	case kb.KindProject:
		return workerProject(e, id)
	case kb.KindTopic:
		topic, found := e.Store.Topic(id)
		return found && topic.Slug == id && len(topic.SensitiveCategories) == 0
	case kb.KindDoc:
		doc, found, err := e.Store.ItemStrict(kind, id)
		return err == nil && found && doc.ID == id && doc.Source == kb.UserWriter && len(doc.SensitiveCategories) == 0 && !kb.DocSensitive(kb.SensitivityOfItem(doc))
	}
	return false
}

func (c *Component) workerFacts(ctx context.Context, e *kb.Engine, query string) ([]assistantwire.KBAgentMatch, string, bool) {
	reader, ok := c.memorySource.(memorySearchReader)
	if !ok || !reader.PrimaryMemoryConfigured() || ctx.Err() != nil {
		return nil, "unavailable", false
	}
	bounds := extmgr.DefaultMemoryReadBounds()
	bounds.TotalMost, bounds.AnswerMost, bounds.MaxPages = 256<<10, 128<<10, 2
	params := wire.MemoryEntriesParams{Query: query, Layers: []string{"fact"}}
	reads := reader.PrimaryMemorySceneReads(ctx, bounds, params, false)
	if ctx.Err() != nil || len(reads) == 0 {
		return nil, "unavailable", false
	}
	var sources []memoryapp.SourceRead
	for _, r := range reads {
		if r.Err != nil || !r.SceneMatched || len(r.Pages) == 0 || len(r.Drops) > 0 {
			return nil, "unavailable", false
		}
		for _, page := range r.Pages {
			if !page.Tagged {
				return nil, "unavailable", false
			}
		}
		sources = append(sources, memoryapp.ReadSource(r.Extension, r.Contribution, r.Dataset, r.Name, r.Pages, nil, true, false))
	}
	merged := memoryapp.MergeSearchSources(sources)
	if !merged.Tagged() || len(merged.SemanticDrops()) != 0 {
		return nil, "unavailable", false
	}
	note := i18n.T(c.host.Lang(ctx), "assistant-settings_tool.agent_memory_notice")
	var rows []assistantwire.KBAgentMatch
	seen := map[string]bool{}
	limited := false
	remaining := 2048 - 1
	for _, entry := range merged.Entries() {
		if ctx.Err() != nil {
			return nil, "unavailable", false
		}
		text := entry.Assistant("").Text
		key := normalizeSearchText(text)
		if !entry.WorkerFact() || seen[key] || privateFactText(text) || kb.AutomatedStatus(text) || !workerSource(e, entry.SourceRef()) {
			continue
		}
		row := assistantwire.KBAgentMatch{Kind: "memory", ID: proto.AssistantEntryID(entry.ID()), Text: text, Note: note}
		data, err := json.Marshal(row)
		if err != nil || len(data)+1 > remaining || len(rows) >= 5 {
			limited = true
			continue
		}
		remaining -= len(data) + 1
		seen[key] = true
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return nil, "empty", limited
	}
	return rows, "ok", limited
}
