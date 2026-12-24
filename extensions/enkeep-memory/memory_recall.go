package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
)

// recallSessionState is the process-local per-session anti-repeat book. It stores
// only item ids/lineage keys and byte counters, never conversation text.
type recallSessionState struct {
	mu             sync.Mutex
	injected       map[string]struct{}
	lineage        map[string]struct{}
	toolErrorBytes int
	lastSeen       time.Time
}

const (
	recallMaxSessions        = 256
	recallFeedbackFileName   = "recall-feedback.jsonl"
	recallFeedbackMaxBytes   = 256 << 10 // rotate guard for the append-only closure log
	recallFeedbackEventLimit = 4096
)

func (a *app) recallSessionFor(id string) *recallSessionState {
	if id == "" {
		// Empty session ids are not persisted across calls; return an ephemeral book.
		return &recallSessionState{injected: map[string]struct{}{}, lineage: map[string]struct{}{}}
	}
	a.recallSessMu.Lock()
	defer a.recallSessMu.Unlock()
	if a.recallSess == nil {
		a.recallSess = map[string]*recallSessionState{}
	}
	if s, ok := a.recallSess[id]; ok {
		s.lastSeen = time.Now()
		return s
	}
	// Bounded registry: evict an arbitrary stale entry when full.
	if len(a.recallSess) >= recallMaxSessions {
		for k := range a.recallSess {
			delete(a.recallSess, k)
			break
		}
	}
	s := &recallSessionState{injected: map[string]struct{}{}, lineage: map[string]struct{}{}, lastSeen: time.Now()}
	a.recallSess[id] = s
	return s
}

// memoryRecall handles the read-only memory.recall method. It is pure-rule on
// the hot projection: no model call, deterministic, far below the first-token
// budget. An optional async light-model refiner is intentionally not wired in
// this shard (capacity confirmation is pending); see recall_refine.go.
func (a *app) memoryRecall(ctx context.Context, raw json.RawMessage) (any, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	var req memsrc.RecallRequest
	if len(raw) == 0 || string(raw) == "null" {
		raw = json.RawMessage(`{}`)
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, &ext.Error{Code: "invalid", Message: "invalid memory.recall parameters: " + err.Error()}
	}
	if req.Contribution != memorySourceID {
		return nil, ext.NoContribution(req.Contribution)
	}
	req.Trigger = strings.TrimSpace(req.Trigger)
	if !memsrc.ValidRecallTrigger(req.Trigger) {
		return nil, &ext.Error{Code: "invalid", Message: "trigger must be one of turn_open|phase_shift|tool_error|miss_retry"}
	}
	if len(req.SessionID) > 128 {
		return nil, &ext.Error{Code: "invalid", Message: "session_id at most 128 bytes"}
	}
	if len(req.Query) > 1024 {
		return nil, &ext.Error{Code: "invalid", Message: "query at most 1024 bytes"}
	}
	if len(req.ToolScopes) > 8 || len(req.Kinds) > 8 || len(req.ItemIDs) > 16 || len(req.ExcludeIDs) > 64 {
		return nil, &ext.Error{Code: "invalid", Message: "too many recall list items"}
	}
	if req.MaxBytes != 0 && (req.MaxBytes < 128 || req.MaxBytes > memsrc.RecallDefaultTotalBytes) {
		return nil, &ext.Error{Code: "invalid", Message: "max_bytes out of range"}
	}

	idx := a.recallIndex.Load()
	if idx == nil {
		// Lazy bounded build from the current published snapshot so the method
		// works before the first Publish worker run.
		idx = a.buildRecallIndexFromSnapshot()
		if idx != nil {
			a.recallIndex.Store(idx)
		}
	}
	if idx == nil {
		return &memsrc.RecallResponse{Items: []memsrc.RecallItem{}, Warnings: []string{"recall_not_ready"}}, nil
	}

	book := a.recallSessionFor(req.SessionID)
	book.mu.Lock()
	injected := make(map[string]struct{}, len(book.injected))
	for k := range book.injected {
		injected[k] = struct{}{}
	}
	toolErrUsed := book.toolErrorBytes
	book.mu.Unlock()

	resp := memsrc.SelectRecall(req, idx, injected, time.Now())

	// tool_error cumulative per-session hard cap (1024 B).
	if req.Trigger == memsrc.RecallTriggerToolError && resp.TotalBytes > 0 {
		if toolErrUsed+resp.TotalBytes > memsrc.RecallToolErrorSessionMaxBytes {
			resp.Items = []memsrc.RecallItem{}
			resp.TotalBytes = 0
			resp.Warnings = append(resp.Warnings, "tool_error_session_cap")
		}
	}

	// Commit anti-repeat state for delivered items.
	if len(resp.Items) > 0 {
		book.mu.Lock()
		for _, it := range resp.Items {
			book.injected[it.ID] = struct{}{}
			if it.LineageKey != "" {
				book.lineage[it.LineageKey] = struct{}{}
				book.injected["lineage:"+it.LineageKey] = struct{}{}
			}
			if req.Trigger == memsrc.RecallTriggerToolError {
				book.toolErrorBytes += memsrc.RenderRecallItemBytes(it)
			}
		}
		book.mu.Unlock()
	}

	// Miss-recall closure: record a content-free feedback event. No raw utterance
	// is stored; only a session hash, trigger, task type and item/handle hint.
	if req.Trigger == memsrc.RecallTriggerMissRetry {
		fb := a.newRecallFeedback(req, resp)
		resp.Feedback = &fb
		a.appendRecallFeedback(fb)
	}

	return &resp, nil
}

func (a *app) newRecallFeedback(req memsrc.RecallRequest, resp memsrc.RecallResponse) memsrc.RecallFeedback {
	h := sha256.Sum256([]byte(req.SessionID))
	injected := make([]string, 0, len(resp.Items))
	for _, it := range resp.Items {
		injected = append(injected, it.ID)
	}
	missed := strings.TrimSpace(req.CatalogHandle)
	if missed == "" && len(req.ItemIDs) > 0 {
		missed = strings.TrimSpace(req.ItemIDs[0])
	}
	return memsrc.RecallFeedback{
		SessionHash:   hex.EncodeToString(h[:])[:16],
		Trigger:       req.Trigger,
		TaskType:      strings.TrimSpace(req.TaskType),
		MissedItemID:  missed,
		CatalogHandle: strings.TrimSpace(req.CatalogHandle),
		InjectedIDs:   injected,
		Kind:          "miss_report",
		Day:           time.Now().Format("2006-01-02"),
	}
}

// buildRecallIndexFromSnapshot projects the current published state through the
// six read-only gates. It never mutates the state or cold layer.
func (a *app) buildRecallIndexFromSnapshot() *memsrc.RecallIndex {
	if a == nil || a.c == nil || a.c.Live == nil {
		return nil
	}
	snap := a.c.Live.Snapshot()
	if snap == nil || snap.State == nil {
		return nil
	}
	st := a.effectiveState(snap.State)
	return BuildRecallIndexFromState(st, a.sharedRejectedLineages(), memsrc.DefaultRecallIndexOptions())
}

// rebuildRecallIndexAfterPublish swaps a fresh bounded index. Called from the
// publish worker (off the store lock); failures leave the previous index.
func (a *app) rebuildRecallIndexAfterPublish(st *store.State) {
	if st == nil {
		return
	}
	idx := BuildRecallIndexFromState(st, a.sharedRejectedLineages(), memsrc.DefaultRecallIndexOptions())
	if idx != nil {
		a.recallIndex.Store(idx)
	}
}

// recallFeedbackSink serializes append-only, privacy-minimized feedback events.
type recallFeedbackSink struct {
	mu     sync.Mutex
	path   string
	bytes  int64
	events int
}

func (a *app) appendRecallFeedback(fb memsrc.RecallFeedback) {
	if a == nil || a.readOnly || a.dataDir == "" {
		return
	}
	a.recallFBmu.Lock()
	if a.recallFB == nil {
		a.recallFB = &recallFeedbackSink{path: filepath.Join(a.dataDir, recallFeedbackFileName)}
	}
	s := a.recallFB
	a.recallFBmu.Unlock()
	s.append(fb)
}

func (s *recallFeedbackSink) append(fb memsrc.RecallFeedback) {
	if s == nil || s.path == "" {
		return
	}
	b, err := json.Marshal(fb)
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.events >= recallFeedbackEventLimit || s.bytes >= recallFeedbackMaxBytes {
		// Rotate once: start a fresh log rather than growing unbounded.
		_ = os.Rename(s.path, s.path+".1")
		s.bytes = 0
		s.events = 0
	}
	f, err := os.OpenFile(s.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	n, _ := f.Write(append(b, '\n'))
	s.bytes += int64(n)
	s.events++
}

// ---- state -> RecallSource adapter ----

// BuildRecallIndexFromState is the thin adapter from the curated store state to
// the gate-driven projection. It is exported for tests and the publish worker.
func BuildRecallIndexFromState(st *store.State, tombstones []entry.LineageTombstone, opts memsrc.RecallIndexOptions) *memsrc.RecallIndex {
	if st == nil {
		return memsrc.BuildRecallIndex(nil, opts)
	}
	sources := make([]memsrc.RecallSource, 0, len(st.Entries))
	for _, e := range st.Entries {
		if e == nil {
			continue
		}
		src := recallSourceFromEntry(st, e)
		if e.Deleted || e.MergedInto != "" {
			src.Tombstoned = true
		}
		if len(tombstones) > 0 && matchesAnyLineageTombstone(e.LedgerRef, evidenceIDs(st, e), entryTexts(e), tombstones) {
			src.Tombstoned = true
		}
		sources = append(sources, src)
	}
	return memsrc.BuildRecallIndex(sources, opts)
}

func recallSourceFromEntry(st *store.State, e *entry.Entry) memsrc.RecallSource {
	src := memsrc.RecallSource{
		ID:           e.ID,
		Facet:        string(e.Facet),
		MemoryClass:  string(e.MemoryClassV06),
		Text:         e.Text,
		Situation:    e.Situation,
		Choice:       e.Choice,
		Fix:          e.Fix,
		Pitfall:      e.Pitfall,
		Object:       e.Object,
		Domain:       e.Domain,
		OriginSpace:  e.OriginSpace,
		TaskType:     e.TaskType,
		TaskHint:     e.TaskHint,
		WorkflowKind: e.WorkflowKind,
		Steps:        e.Steps,
		AntiPatterns: e.AntiPatterns,
		LineageKey:   e.LedgerRef,
		SourceRef:    e.OriginVersion,
		UpdatedAt:    e.Updated,
		LastDay:      e.Last,
		FirstDay:     e.First,
		ActiveDays:   e.ActiveDays,
		Sessions:     e.Sessions,
		Count:        e.Count,
		Origin:       string(e.Origin),
		Flags:        e.Flags,
		Rejected:     !e.Live(),
		CounterCount: len(e.Counters),
	}
	if e.MemoryClass == "" {
		src.MemoryClass = string(e.MemoryClass)
	}
	if e.User != nil || e.Pinned {
		src.UserEdited = true
		src.UserCorrected = e.User != nil
		src.Confirmed = e.Pinned
	}
	for _, v := range e.Verdicts {
		if v.Mark == "right" {
			src.Confirmed = true
			if v.By == "user" {
				src.UserCorrected = true
			}
		}
		if v.Mark == "wrong" {
			src.AgainstCount++
		}
	}
	var cats []string
	for _, c := range e.Categories {
		if c.Name != "" {
			cats = append(cats, c.Name)
		}
	}
	if e.Sensitive != "" {
		cats = append(cats, e.Sensitive)
	}
	src.Categories = cats

	userEvidence, hasAgentEvidence := false, false
	var sessionClasses []string
	for _, ev := range st.EntryEvidence(e) {
		if ev.Role == "user" || ev.Who == entry.WhoSelf {
			userEvidence = true
		}
		if ev.Role == "assistant" || ev.Role == "agent" || ev.Role == "agent_draft" {
			hasAgentEvidence = true
		}
		if sc := string(ev.SessionClass); sc != "" {
			sessionClasses = append(sessionClasses, sc)
		}
	}
	src.SpeakerUser = userEvidence
	src.AssistantOnly = hasAgentEvidence && !userEvidence && e.User == nil

	// Tool scope / error signature derivation for the narrowed pitfall family.
	if scope := deriveRecallToolScope(e); scope != "" {
		src.ToolScope = scope
		src.ErrorSigs = deriveRecallErrorSigs(e)
	}
	src.Entities = deriveRecallEntities(e)
	return src
}

func evidenceIDs(st *store.State, e *entry.Entry) []string {
	evs := st.EntryEvidence(e)
	out := make([]string, 0, len(evs))
	for _, ev := range evs {
		if ev.Ref != "" {
			out = append(out, ev.Ref)
		}
	}
	return out
}

func entryTexts(e *entry.Entry) []string {
	return []string{e.Text, e.Pitfall, e.Choice, e.Fix}
}

// deriveRecallToolScope normalizes an existing tool/host anchor into one of the
// four allowed families. It never fabricates a scope for Persona's own MCP
// tools or for anchor-free prose.
func deriveRecallToolScope(e *entry.Entry) string {
	candidates := []string{e.Object, e.Type, e.Impact.Object}
	for _, sc := range e.Scopes {
		if sc.Kind == entry.ScopeObject {
			candidates = append(candidates, sc.Name)
		}
	}
	for _, c := range candidates {
		c = strings.ToLower(strings.TrimSpace(c))
		if c == "" {
			continue
		}
		if strings.HasPrefix(c, "mcp:persona") || strings.Contains(c, "persona_tool") || strings.Contains(c, "report_to_supervisor") {
			return ""
		}
		for _, fam := range []string{"cli:", "host:", "shell:", "runtime:"} {
			if strings.HasPrefix(c, fam) && len(c) > len(fam) {
				return c
			}
		}
	}
	// Conservative family inference from well-known environment anchors.
	blob := strings.ToLower(strings.Join(candidates, " "))
	switch {
	case strings.Contains(blob, "ssh") || strings.Contains(blob, "remote host") || strings.Contains(blob, "host-"):
		return "host:" + firstAnchorToken(candidates)
	case strings.Contains(blob, "docker") || strings.Contains(blob, "container") || strings.Contains(blob, "podman"):
		return "runtime:" + firstAnchorToken(candidates)
	case strings.Contains(blob, "zsh") || strings.Contains(blob, "bash") || strings.Contains(blob, "heredoc") || strings.Contains(blob, "alias"):
		return "shell:" + firstAnchorToken(candidates)
	case strings.Contains(blob, "git") || strings.Contains(blob, "gh ") || strings.HasPrefix(blob, "git"):
		return "cli:git"
	}
	return ""
}

func firstAnchorToken(candidates []string) string {
	for _, c := range candidates {
		c = strings.TrimSpace(c)
		if c != "" && len(c) <= 48 {
			return strings.ToLower(c)
		}
	}
	return "env"
}

func deriveRecallErrorSigs(e *entry.Entry) []string {
	raw := strings.TrimSpace(e.Pitfall)
	if raw == "" {
		raw = strings.TrimSpace(e.Text)
	}
	if raw == "" {
		return nil
	}
	sig := memsrc.NormalizeErrorSignature(raw)
	if sig == "" {
		return nil
	}
	return []string{sig}
}

func deriveRecallEntities(e *entry.Entry) []string {
	var out []string
	seen := map[string]bool{}
	add := func(v string) {
		v = strings.ToLower(strings.TrimSpace(v))
		if v == "" || seen[v] {
			return
		}
		seen[v] = true
		out = append(out, v)
	}
	add(e.Object)
	add(e.Subject)
	add(e.Target)
	for _, p := range e.ObservedSceneTypes {
		add(p)
	}
	return out
}
