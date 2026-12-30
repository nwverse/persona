package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

func (c config) pagesOn() bool { return c.Enabled && c.AllowWrites && c.StandingPages }

func (c config) pageScopes() []scope {
	scopes := []scope{{"global", "main"}}
	for _, id := range strings.Split(c.StandingProjects, ",") {
		s := scope{"project", strings.TrimSpace(id)}
		if s.valid() && !slices.Contains(scopes, s) {
			scopes = append(scopes, s)
		}
	}
	return scopes
}

type tagFilter struct {
	Tags    []string `json:"tags"`
	Match   string   `json:"match"`
	Resolve string   `json:"resolve"`
}

type modelTrigger struct {
	Match    string      `json:"tags_match"`
	Mode     string      `json:"mode"`
	Budget   string      `json:"budget"`
	Facts    []string    `json:"fact_types"`
	Exclude  bool        `json:"exclude_mental_models"`
	Auto     bool        `json:"refresh_after_consolidation"`
	Groups   []tagFilter `json:"tag_groups,omitempty"`
	Cron     string      `json:"refresh_cron,omitempty"`
	FullCron string      `json:"full_refresh_cron,omitempty"`
}

func triggerFor(tags []string) modelTrigger {
	t := modelTrigger{Match: "all_strict", Mode: "full", Budget: "low", Facts: []string{"world", "experience"}, Exclude: true}
	if len(tags) > 0 {
		t.Groups = []tagFilter{{tags, "any_strict", "exact"}}
	}
	return t
}

type modelSubmission struct {
	OperationID string `json:"operation_id"`
}

// Both explicit reflection and standing pages use the same full synthesis.
// An extra flat tag matches no retained document on engines without tag_groups.
func (b *bank) submitModel(ctx context.Context, m modelRecord, name, query string, exists bool, documents []string) (modelSubmission, error) {
	var reply modelSubmission
	path := b.path + "/mental-models"
	tags := m.tags()
	if len(documents) > 0 {
		tags = append(tags, "persona-page:"+m.ID)
	}
	definition := map[string]any{"name": name, "source_query": query, "tags": tags, "max_tokens": 512, "trigger": triggerFor(documents)}
	if exists {
		path += "/" + m.ID
		if len(documents) > 0 {
			if err := b.client.request(ctx, http.MethodPatch, path, definition, nil); err != nil {
				return reply, err
			}
		}
		path += "/refresh"
		definition = map[string]any{"mode": "full"}
	} else {
		definition["id"] = m.ID
	}
	err := b.client.request(ctx, http.MethodPost, path, definition, &reply)
	return reply, err
}

// Store no synthesized text. The digest ties a completed provider readback
// to exactly the inputs reserved before submission, even across restarts.
type pageProgress struct {
	Attempt int64  `json:"attempt"`
	Pending string `json:"pending,omitempty"`
	Content string `json:"content,omitempty"`
}

type pagePlan struct {
	id, name, query string
	refs, tags      []string
}

func (p pagePlan) fingerprint() string { return digest([]any{p.query, p.tags, p.refs}) }

// Only versioned, explicitly shared original documents are eligible. A
// project summary can have identical scope tags, so scope alone is unsafe.
func (s bankState) pagePlan(sc scope) pagePlan {
	p := pagePlan{id: "model-" + digest([]any{"standing-v1", sc}), name: "Standing rules", query: "What long-term rules still apply? Use the user's current wording and language."}
	if sc.Kind == "project" {
		p.name = "Project status"
		p.query = "What is the project's current status according to the latest decisions? Answer in the original language."
	}
	latest := map[string]documentRecord{}
	for _, d := range s.Documents {
		if d.Scope != sc || d.Visibility != "shared" || len(d.Categories) != 0 || d.Topic != "" || (sc.Kind == "global" && d.projectID() != "") || (sc.Kind == "project" && d.projectID() != sc.ID) {
			continue
		}
		parts := strings.Split(d.Source.ID, ":")
		if len(parts) != 3 || parts[0] != "shared" || len(parts[1]) != 24 || parts[2] == "" {
			continue
		}
		old, ok := latest[parts[2]]
		if ok && old.Source.Revision == d.Source.Revision {
			return pagePlan{}
		}
		if !ok || d.Source.Revision > old.Source.Revision {
			latest[parts[2]] = d
		}
	}
	for _, d := range latest {
		if d.Uncommitted {
			return pagePlan{}
		}
		if d.committed() {
			p.refs = append(p.refs, d.Source.ID)
			p.tags = append(p.tags, documentTag(d.Source.documentID()))
		}
	}
	if len(p.refs) == 0 || len(p.refs) > 32 {
		return pagePlan{}
	}
	slices.Sort(p.refs)
	slices.Sort(p.tags)
	return p
}

func (b *bank) verifiedPage(ctx context.Context, m modelRecord, p pagePlan) (string, error) {
	model, err := b.readModel(ctx, m)
	if err != nil {
		return "", err
	}
	if model.Stale || model.Failed != "" || model.Query != p.query || model.Name != p.name || digest(model.Trigger) != digest(triggerFor(p.tags)) || strings.TrimSpace(model.Content) == "" || utf8.RuneCountInString(model.Content) > 4096 {
		return "", errConflict
	}
	return model.Content, nil
}

func (e *engine) maintainPages(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		if err := e.advancePages(ctx, time.Now()); err != nil && ctx.Err() == nil {
			slog.Warn("Standing page maintenance deferred")
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// At most one submission per pass. Never hold a bank intent while waiting
// for synthesis. Purge sees the model and operation in the normal ledger.
func (e *engine) advancePages(ctx context.Context, now time.Time) error {
	cfg := e.currentConfig()
	if !cfg.pagesOn() {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	b, err := e.openBank(ctx, e.configuredPartition("main"), true)
	if err != nil {
		return err
	}
	defer b.close()
	if !b.state.Created || b.state.Rebuild || b.state.Intent != nil {
		return nil
	}
	b.state.PageCharges = slices.DeleteFunc(b.state.PageCharges, func(t int64) bool { return t <= now.Add(-24*time.Hour).Unix() })
	for _, sc := range cfg.pageScopes() {
		p := b.state.pagePlan(sc)
		if p.id == "" {
			continue
		}
		m, exists := b.state.Models[p.id]
		if exists && (m.Scope != sc || m.Visibility != "shared" || m.Page == nil) {
			return errConflict
		}
		if exists && m.Page.Pending != "" {
			op, err := b.client.operationStatus(ctx, b.path, m.Page.Pending)
			if err != nil {
				slog.Warn("Standing page status unavailable")
				continue
			}
			switch op.Status {
			case "pending", "processing":
				continue
			case "completed":
				if m.Digest == p.fingerprint() {
					content, err := b.verifiedPage(ctx, m, p)
					if err != nil {
						slog.Warn("Standing page completion unverified")
						continue
					}
					m.Page.Content = digest(content)
				}
				m.Operations = appendOperations(m.Operations, op)
			default:
				slog.Warn("Standing page synthesis failed")
			}
			m.Page.Pending = ""
			b.state.Models[p.id] = m
			if err := b.save(); err != nil {
				return err
			}
		}
		if len(b.state.PageCharges) >= 24 || exists && (m.Digest == p.fingerprint() || now.Unix()-m.Page.Attempt < 3600) {
			continue
		}
		m.ID, m.Scope, m.Visibility, m.Digest = p.id, sc, "shared", p.fingerprint()
		m.Revision++
		m.Generation = b.state.Generation
		m.Page = &pageProgress{Attempt: now.Unix()}
		b.state.Models[m.ID] = m
		b.state.PageCharges = append(b.state.PageCharges, now.Unix())
		if err := b.save(); err != nil {
			return err
		}
		response, err := b.submitModel(ctx, m, p.name, p.query, exists, p.tags)
		if err != nil || !providerIDPattern.MatchString(response.OperationID) {
			return errBusy
		}
		m.Page.Pending = response.OperationID
		m.Operations = append(m.Operations, response.OperationID)
		b.state.Models[m.ID] = m
		return b.save()
	}
	return nil
}

func (e *engine) addStandingPages(ctx context.Context, env entriesEnvelope, out *entriesAnswer) {
	if env.ContractVersion != 2 || env.DatasetID != e.currentConfig().DatasetID || env.Scope != "owner" || !env.IncludeAssistantOnly || env.Visibility != "private" || env.Topic != "" || env.After != "" || !slices.Equal(env.Layers, []string{"interaction_rule", "domain_principle"}) || (env.CallerScene != wire.MemoryCallerSceneOwnerMain && env.CallerScene != wire.MemoryCallerSceneOwnerLeader) {
		return
	}
	cfg := e.currentConfig()
	ctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	b, err := e.bankFor(e.configuredPartition("main"))
	if err != nil {
		return
	}
	// Ledger saves are atomic renames. Keep the original file open so its
	// identity cannot be reused while the provider read is outstanding.
	ledger, err := openNoFollow(b.file)
	if err != nil {
		slog.Warn("Standing page ledger unavailable")
		return
	}
	defer ledger.Close()
	before, err := ledger.Stat()
	if err != nil || !before.Mode().IsRegular() {
		return
	}
	state, err := b.loadState()
	if err != nil || state.Rebuild || state.Intent != nil {
		slog.Warn("Standing pages unavailable during ledger update")
		return
	}
	for _, sc := range cfg.pageScopes() {
		if len(out.Entries) >= env.Limit {
			break
		}
		layer := "interaction_rule"
		project := ""
		if sc.Kind == "project" {
			if env.Project != sc.ID || !slices.Equal(env.Projects, []string{sc.ID}) {
				continue
			}
			project, layer = sc.ID, "domain_principle"
		}
		p := state.pagePlan(sc)
		m := state.Models[p.id]
		if m.Page == nil || m.Page.Pending != "" || m.Page.Content == "" || m.Scope != sc || m.Visibility != "shared" || m.Digest != p.fingerprint() {
			slog.Warn("Standing page missing, refreshing or withdrawn")
			continue
		}
		one, stop := context.WithTimeout(ctx, 45*time.Millisecond)
		content, err := b.verifiedPage(one, m, p)
		stop()
		if err != nil || digest(content) != m.Page.Content {
			slog.Warn("Standing page readback unavailable or changed")
			continue
		}
		entry := wire.MemoryEntry{ID: p.id, Standing: true, Text: content, Layer: layer, Status: "active", Domain: "general", SourceRef: p.refs[0], SourceRefs: p.refs, Observation: true, Categories: []string{}}
		if project != "" {
			entry.Subjects = []string{"project:" + project}
		}
		out.Entries = append(out.Entries, entry)
		out.labels = append(out.labels, entryLabels{Space: "main", Project: project, Visibility: "private"})
	}
	// A purge, edit or refresh may have committed while the GET was in flight.
	if len(out.Entries) > 0 {
		current, err := os.Lstat(b.file)
		if err != nil || !os.SameFile(before, current) || ctx.Err() != nil {
			out.Entries = []wire.MemoryEntry{}
			out.labels = nil
			slog.Warn("Standing pages changed during read")
		}
	}
}
