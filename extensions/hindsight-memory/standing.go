package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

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

type modelTrigger struct {
	Match       string   `json:"tags_match"`
	Mode        string   `json:"mode"`
	Budget      string   `json:"budget"`
	Facts       []string `json:"fact_types"`
	Exclude     bool     `json:"exclude_mental_models"`
	Auto        bool     `json:"refresh_after_consolidation"`
	Chunks      bool     `json:"include_chunks,omitempty"`
	Recall      int      `json:"recall_max_tokens,omitempty"`
	ChunkTokens int      `json:"recall_chunks_max_tokens,omitempty"`
	Trace       bool     `json:"keep_trace,omitempty"`
}

type modelSubmission struct {
	OperationID string `json:"operation_id"`
}

func (b *bank) submitModel(ctx context.Context, m modelRecord, name, query string, exists bool, mode string) (modelSubmission, error) {
	var reply modelSubmission
	path := b.path + "/mental-models"
	t := modelTrigger{Match: "all_strict", Mode: "full", Budget: "low", Facts: []string{"world", "experience"}, Exclude: true}
	tokens := 512
	if m.Page != nil {
		tokens = m.Scope.pageTokens()
		t.Mode, t.Chunks, t.Recall, t.ChunkTokens, t.Trace = "delta", true, 16384, 12288, true
	}
	definition := map[string]any{"id": m.ID, "name": name, "source_query": query, "tags": m.tags(), "max_tokens": tokens, "trigger": t}
	if exists {
		path += "/" + m.ID + "/refresh"
		definition = map[string]any{"mode": mode}
	}
	err := b.client.request(ctx, http.MethodPost, path, definition, &reply)
	return reply, err
}

func (sc scope) pageTokens() int {
	if sc.Kind == "project" {
		return 4096
	}
	return 8192
}

func (sc scope) originalTag() string { return "persona-original:" + digest(sc) }
func (sc scope) pageID() string      { return "model-" + digest([]any{"standing-v2", sc}) }
func (sc scope) question() (string, string) {
	if sc.Kind == "project" {
		return "Project status", "What is the current project status according to the latest decisions? Answer in the original language."
	}
	return "Standing rules", "List all current long-term user rules in their original language, preserving wording and exceptions. Omit superseded or withdrawn rules."
}

// The host supplies current source bindings. Mixed historical project streams
// require the existing decision evidence because summaries share their ID.
type originals map[string][]string

func (a originals) tag(d documentRecord) string {
	if !d.committed() || d.Categories == nil || len(d.Categories) > 0 || d.Topic != "" || !validVisibility(d.Visibility) || (d.Scope != (scope{"global", "main"}) && d.Scope.Kind != "project") {
		return ""
	}
	id := d.Source.ID
	grant := a[id]
	if strings.HasPrefix(id, "legacy-md:") && d.projectID() == "" {
		grant = []string{""}
	}
	if len(grant) == 0 || d.projectID() != "" && d.projectID() != grant[0] || d.Scope.Kind == "project" && d.Scope.ID != grant[0] {
		return ""
	}
	if len(grant) > 1 && (d.ContentHash == "" || !slices.Contains(grant[1:], d.ContentHash)) {
		return ""
	}
	if grant[0] == "" {
		return scope{"global", "main"}.originalTag()
	}
	return scope{"project", grant[0]}.originalTag()
}

type pageProgress struct {
	Pending string `json:"pending,omitempty"`
	Reset   bool   `json:"reset,omitempty"`
	Attempt int64  `json:"attempt"`
}

func (s bankState) resetPage(tag string) {
	for _, m := range s.Models {
		if m.Page != nil && m.Scope.originalTag() == tag {
			m.Page.Reset = true
		}
	}
}

// Apply one scope tag to historical and newly retained originals. Persist
// additions before PATCH so an interrupted write can always be revoked.
func (b *bank) syncTags(ctx context.Context, a originals, tag string) (bool, error) {
	var add, remove []string
	found := false
	for id, d := range b.state.Documents {
		if d.Original != "" && d.Original != tag {
			continue
		}
		if a.tag(d) == tag {
			found = true
			if d.Original == "" || d.TagPending {
				d.Original, d.TagPending = tag, true
				b.state.Documents[id] = d
				add = append(add, id)
			}
		} else if d.Original == tag {
			remove = append(remove, id)
			b.state.resetPage(tag)
		}
	}
	if len(add)+len(remove) == 0 {
		return found, nil
	}
	if err := b.save(); err != nil {
		return false, err
	}
	for _, id := range append(remove, add...) {
		d := b.state.Documents[id]
		action := "add_tags"
		if a.tag(d) != tag {
			action = "remove_tags"
			d.Original = ""
		}
		err := b.client.request(ctx, http.MethodPatch, b.path+"/documents/"+id, map[string][]string{action: {tag}}, nil)
		if err != nil && !(missing(err) && action == "remove_tags") {
			_ = b.save()
			return false, err
		}
		d.TagPending = false
		b.state.Documents[id] = d
	}
	return found, b.save()
}

func (b *bank) page(ctx context.Context, m modelRecord) (providerModel, error) {
	model, err := b.readModel(ctx, m)
	if err != nil {
		return model, err
	}
	name, q := m.Scope.question()
	if model.Query != q || model.Name != name || model.Trigger.Match != "all_strict" || !model.Trigger.Exclude || model.Trigger.Mode != "delta" || model.Trigger.Auto || !slices.Equal(model.Trigger.Facts, []string{"world", "experience"}) || len(model.Tags) != 2 {
		return model, errConflict
	}
	return model, nil
}

func (e *engine) advancePages(ctx context.Context, env entriesEnvelope) (bool, error) {
	cfg := e.currentConfig()
	if !cfg.pagesOn() || env.DatasetID != cfg.DatasetID || env.ExperimentalEvidence["global"] == nil {
		return false, errDenied
	}
	b, err := e.openBank(ctx, e.configuredPartition("main"), true)
	if err != nil {
		return false, err
	}
	defer b.close()
	if !b.state.Created || b.state.Rebuild || b.state.Intent != nil {
		return false, nil
	}
	now := time.Now()
	b.state.PageCharges = slices.DeleteFunc(b.state.PageCharges, func(t int64) bool { return t <= now.Add(-24*time.Hour).Unix() })
	for _, sc := range cfg.pageScopes() {
		if sc.Kind == "project" && env.ExperimentalEvidence["project:"+sc.ID] == nil {
			continue
		}
		m, exists := b.state.Models[sc.pageID()]
		if exists && (m.Page == nil || m.Scope != sc || m.Visibility != "private") {
			return false, errConflict
		}
		if exists && m.Page.Pending != "" {
			op, err := b.client.operationStatus(ctx, b.path, m.Page.Pending)
			if err != nil || op.Status == "pending" || op.Status == "processing" {
				continue
			}
			m.Page.Pending = ""
			m.Page.Reset = m.Page.Reset || op.Status != "completed"
			m.Operations = appendOperations(m.Operations, op)
			b.state.Models[m.ID] = m
			if err := b.save(); err != nil {
				return false, err
			}
		}
		found, err := b.syncTags(ctx, env.ExperimentalEvidence, sc.originalTag())
		if err != nil {
			return false, err
		}
		if !found || len(b.state.PageCharges) >= 24 || exists && now.Unix()-m.Page.Attempt < 3600 {
			continue
		}
		mode := "delta"
		if exists {
			model, err := b.page(ctx, m)
			if missing(err) {
				exists = false
			} else if err != nil {
				slog.Warn("Standing page unavailable")
				continue
			} else if m.Page.Reset {
				mode = "full"
			} else if !model.Stale {
				continue
			}
		}
		name, q := sc.question()
		m.ID, m.Scope, m.Visibility, m.Page = sc.pageID(), sc, "private", &pageProgress{Attempt: now.Unix(), Reset: true}
		b.state.Models[m.ID] = m
		b.state.PageCharges = append(b.state.PageCharges, now.Unix())
		if err := b.save(); err != nil {
			return false, err
		}
		response, err := b.submitModel(ctx, m, name, q, exists, mode)
		if err != nil || !providerIDPattern.MatchString(response.OperationID) {
			return false, errBusy
		}
		m.Page.Pending, m.Page.Reset = response.OperationID, false
		m.Operations = append(m.Operations, response.OperationID)
		b.state.Models[m.ID] = m
		return true, b.save()
	}
	return false, nil
}

func (e *engine) addStandingPages(ctx context.Context, env entriesEnvelope, out *entriesAnswer) {
	if env.ExperimentalEvidence["global"] == nil || env.Space != "" || env.ContractVersion != 2 || env.DatasetID != e.currentConfig().DatasetID || env.Scope != "owner" || !env.IncludeAssistantOnly || env.Visibility != "private" || env.Topic != "" || env.After != "" || !slices.Equal(env.Layers, []string{"interaction_rule", "domain_principle"}) || (env.CallerScene != wire.MemoryCallerSceneOwnerMain && env.CallerScene != wire.MemoryCallerSceneOwnerLeader) {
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
			if env.ExperimentalEvidence["project:"+sc.ID] == nil || env.Project != sc.ID || !slices.Equal(env.Projects, []string{sc.ID}) {
				continue
			}
			project, layer = sc.ID, "domain_principle"
		}
		m := state.Models[sc.pageID()]
		if m.Page == nil || m.Page.Pending != "" || m.Page.Reset || m.Scope != sc || m.Visibility != "private" || !state.ready(sc, env.ExperimentalEvidence) {
			slog.Warn("Standing page missing, refreshing or withdrawn")
			continue
		}
		one, stop := context.WithTimeout(ctx, 45*time.Millisecond)
		model, err := b.page(one, m)
		stop()
		if err != nil || model.Stale || model.Failed != "" || strings.TrimSpace(model.Content) == "" {
			slog.Warn("Standing page stale or unavailable")
			continue
		}
		if len(model.Content) >= sc.pageTokens() {
			slog.Warn("Large standing page", "bytes", len(model.Content), "provider_token_limit", sc.pageTokens())
		}
		entry := wire.MemoryEntry{ID: m.ID, Standing: true, Text: model.Content, Layer: layer, Status: "active", Domain: "general", SourceRef: m.ID, Categories: []string{}}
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

func (s bankState) ready(sc scope, a originals) bool {
	tag := sc.originalTag()
	found := false
	for _, d := range s.Documents {
		if want := a.tag(d); d.Original == tag || want == tag {
			if d.TagPending || d.Original != tag || want != tag {
				return false
			}
			found = true
		}
	}
	return found
}
