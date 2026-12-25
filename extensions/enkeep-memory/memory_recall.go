package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
)

// recallSessionState is the process-local per-session anti-repeat book. It stores
// only item ids/lineage markers and byte counters, never conversation text.
type recallSessionState struct {
	mu             sync.Mutex
	injected       map[string]struct{}
	order          []string // FIFO item ids for per-session cap eviction
	toolErrorBytes int
	lastSeen       time.Time
}

const (
	recallMaxSessions           = 256
	recallSessionTTL            = 30 * time.Minute
	recallMaxInjectedPerSession = 512
	recallFeedbackFileName      = "recall-feedback.jsonl"
	recallFeedbackMaxBytes      = 256 << 10 // rotate guard for the append-only closure log
	recallFeedbackEventLimit    = 4096
)

func newRecallSessionState(now time.Time) *recallSessionState {
	return &recallSessionState{injected: map[string]struct{}{}, lastSeen: now}
}

// recallSessionFor returns the session book, sweeping expired sessions and
// evicting the least-recently-seen session when the registry is full. It never
// randomly deletes an active session.
func (a *app) recallSessionFor(id string) *recallSessionState {
	if id == "" {
		// Empty session ids are not persisted across calls; return an ephemeral book.
		return newRecallSessionState(time.Now())
	}
	a.recallSessMu.Lock()
	defer a.recallSessMu.Unlock()
	if a.recallSess == nil {
		a.recallSess = map[string]*recallSessionState{}
	}
	now := time.Now()
	for k, s := range a.recallSess {
		if now.Sub(s.lastSeen) > recallSessionTTL {
			delete(a.recallSess, k)
		}
	}
	if s, ok := a.recallSess[id]; ok {
		s.lastSeen = now
		return s
	}
	cap := a.recallMaxSessions
	if cap <= 0 {
		cap = recallMaxSessions
	}
	if len(a.recallSess) >= cap {
		var oldestKey string
		var oldest time.Time
		first := true
		for k, s := range a.recallSess {
			if first || s.lastSeen.Before(oldest) {
				oldestKey, oldest, first = k, s.lastSeen, false
			}
		}
		delete(a.recallSess, oldestKey)
	}
	s := newRecallSessionState(now)
	a.recallSess[id] = s
	return s
}

// commitLocked records delivered ids and lineage markers and enforces the
// per-session injected-key cap. Both item ids and "lineage:<key>" markers go
// through one FIFO queue so every map key is bounded and a lineage marker can
// never outlive the cap as a permanent block. Caller holds book.mu.
func (s *recallSessionState) commitLocked(items []memsrc.RecallItem, trigger string) {
	addKey := func(k string) {
		if k == "" {
			return
		}
		if _, exists := s.injected[k]; exists {
			return
		}
		s.injected[k] = struct{}{}
		s.order = append(s.order, k)
	}
	for _, it := range items {
		addKey(it.ID)
		if it.LineageKey != "" {
			addKey("lineage:" + it.LineageKey)
		}
		if trigger == memsrc.RecallTriggerToolError {
			s.toolErrorBytes += memsrc.RenderRecallItemBytes(it)
		}
	}
	for len(s.order) > recallMaxInjectedPerSession {
		oldest := s.order[0]
		s.order = s.order[1:]
		delete(s.injected, oldest)
	}
}

// memoryRecall handles the read-only memory.recall method. It is pure-rule on
// the hot projection: no model call, deterministic, far below the first-token
// budget. An optional async light-model refiner is intentionally not wired in
// this slice (capacity confirmation is pending); see recall_refine.go.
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
	if idx == nil || !idx.IncludesSidecars() {
		// Lazy bounded build (or one-time upgrade of a startup state-only cache)
		// from the current published snapshot and read-only sidecars so the
		// method works consistently before or after the first Publish worker run.
		if built := a.buildRecallIndexFromSnapshot(); built != nil {
			idx = built
			a.recallIndex.Store(idx)
		}
	}
	if idx == nil {
		return &memsrc.RecallResponse{Items: []memsrc.RecallItem{}, Warnings: []string{"recall_not_ready"}}, nil
	}

	// Ephemeral query-scoped lookup over already-resident live state entries and
	// in-memory sidecars so specific entities, people, confirmed portrait claims,
	// and scoped rules that did not fit the bounded <200 KB hot index still
	// participate in the same single recall pipeline (same six gates, shared IDF
	// weights, domain hard wall, dedup, anti-repeat, and 1400 B cap). Runs
	// outside the session lock with zero disk IO and zero retained heap.
	var liveExtras []memsrc.RecallItem
	var corpusStats *memsrc.RecallCorpusStats
	if req.Trigger != memsrc.RecallTriggerToolError && a.c != nil && a.c.Live != nil {
		if snap := a.c.Live.Snapshot(); snap != nil && snap.State != nil {
			liveIn := RecallProjectionInputs{
				State:      a.effectiveState(snap.State),
				Tombstones: a.sharedRejectedLineages(),
			}
			if a.ov != nil {
				liveIn.Overview = a.ov.Snapshot()
			}
			liveIn.Portrait = a.portraitLoadedSnapshot()
			liveIn.Ledger = a.ledgerSnapshot()
			liveExtras, corpusStats = QueryLiveRecallCandidatesFromInputs(liveIn, req, memsrc.DefaultRecallIndexOptions())
		}
	}

	book := a.recallSessionFor(req.SessionID)

	// Hold the session lock across selection, the cumulative tool-error cap
	// check and commit so concurrent same-session calls cannot race the
	// anti-repeat / byte accounting. Selection is pure CPU (<5ms).
	book.mu.Lock()
	var resp memsrc.RecallResponse
	capBlocked := false
	if req.Trigger == memsrc.RecallTriggerToolError && book.toolErrorBytes >= memsrc.RecallToolErrorSessionMaxBytes {
		capBlocked = true
	} else {
		resp = memsrc.SelectRecallWithStats(req, idx, liveExtras, corpusStats, book.injected, time.Now())
		if req.Trigger == memsrc.RecallTriggerToolError && resp.TotalBytes > 0 &&
			book.toolErrorBytes+resp.TotalBytes > memsrc.RecallToolErrorSessionMaxBytes {
			resp.Items = []memsrc.RecallItem{}
			resp.TotalBytes = 0
			resp.Warnings = append(resp.Warnings, "tool_error_session_cap")
		} else if len(resp.Items) > 0 {
			book.commitLocked(resp.Items, req.Trigger)
		}
	}
	book.mu.Unlock()

	if capBlocked {
		resp = memsrc.RecallResponse{
			Items:    []memsrc.RecallItem{},
			Warnings: []string{"tool_error_session_cap"},
		}
	}

	// Miss-recall closure: record a content-free feedback event. No raw utterance
	// is stored; only a session hash, trigger, task type and item/handle hint.
	// File IO happens outside the session lock.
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

// RecallProjectionInputs bundles the read-only state and sidecar snapshots
// projected into the single unified recall index.
type RecallProjectionInputs struct {
	State      *store.State
	Overview   *overview.State
	Portrait   *portrait.Portrait
	Ledger     *ledger.State
	Stances    *stance.State
	Tombstones []entry.LineageTombstone
}

func (a *app) recallProjectionInputs(st *store.State) RecallProjectionInputs {
	in := RecallProjectionInputs{
		State:      st,
		Tombstones: a.sharedRejectedLineages(),
	}
	if a == nil {
		return in
	}
	if a.ov != nil {
		in.Overview = a.ov.Snapshot()
	}
	in.Portrait = a.portraitLoadedSnapshot()
	in.Ledger = a.ledgerSnapshot()
	if dir := strings.TrimSpace(a.dataDir); dir != "" {
		// Read-only load of legacy stances-state.json only; never writes disk
		// and never touches shadow stance v2 or analogy directories.
		if stState, err := stance.Load(dir); err == nil && stState != nil && len(stState.Records) > 0 {
			in.Stances = stState
		}
	}
	return in
}

// buildRecallIndexFromSnapshot projects the current published state and
// read-only sidecars through the six gates. It never mutates state or cold data.
func (a *app) buildRecallIndexFromSnapshot() *memsrc.RecallIndex {
	if a == nil || a.c == nil || a.c.Live == nil {
		return nil
	}
	snap := a.c.Live.Snapshot()
	if snap == nil || snap.State == nil {
		return nil
	}
	st := a.effectiveState(snap.State)
	opts := memsrc.DefaultRecallIndexOptions()
	opts.IncludesSidecars = true
	return BuildRecallIndexFromInputs(a.recallProjectionInputs(st), opts)
}

// rebuildRecallIndexAfterPublish swaps a fresh bounded index. Called from the
// publish worker (off the store lock); failures leave the previous index.
func (a *app) rebuildRecallIndexAfterPublish(st *store.State) {
	if st == nil {
		return
	}
	opts := memsrc.DefaultRecallIndexOptions()
	opts.IncludesSidecars = true
	idx := BuildRecallIndexFromInputs(a.recallProjectionInputs(st), opts)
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
		a.recallFB = newRecallFeedbackSink(filepath.Join(a.dataDir, recallFeedbackFileName))
	}
	s := a.recallFB
	a.recallFBmu.Unlock()
	s.append(fb)
}

// newRecallFeedbackSink opens the append-only closure log and accounts for its
// existing size/event count so the rotation bounds are correct across restarts.
func newRecallFeedbackSink(path string) *recallFeedbackSink {
	s := &recallFeedbackSink{path: path}
	if info, err := os.Stat(path); err == nil && !info.IsDir() {
		s.bytes = info.Size()
		if data, err := os.ReadFile(path); err == nil {
			for _, b := range data {
				if b == '\n' {
					s.events++
				}
			}
		}
	}
	return s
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
	return BuildRecallIndexFromInputs(RecallProjectionInputs{
		State:      st,
		Tombstones: tombstones,
	}, opts)
}

// BuildRecallIndexFromInputs projects state entries, contacts/graph relations,
// overview patterns, confirmed portrait claims (excluding health), active
// ledger rules, and verified legacy stances through the single unified recall
// pipeline.
func BuildRecallIndexFromInputs(in RecallProjectionInputs, opts memsrc.RecallIndexOptions) *memsrc.RecallIndex {
	capHint := 0
	if in.State != nil {
		capHint += len(in.State.Entries) + len(in.State.Contacts)
	}
	if in.Overview != nil {
		capHint += len(in.Overview.Patterns)
	}
	if in.Ledger != nil {
		capHint += len(in.Ledger.Rules)
	}
	if in.Stances != nil {
		capHint += len(in.Stances.Records)
	}
	sources := make([]memsrc.RecallSource, 0, capHint)
	entityNames := buildRecallEntityNameLookup(in.State)

	if in.State != nil {
		for _, e := range in.State.Entries {
			if e == nil {
				continue
			}
			// Preserve people-card privacy line: only objective facts and
			// commitments enter recall unless user-authored.
			if e.Facet == entry.People && e.User == nil &&
				(e.Inferred || e.ReportedOnly || (e.Part != "" && e.Part != entry.PartFact && e.Part != entry.PartCommitment)) {
				continue
			}
			src := recallSourceFromEntryWithLookup(in.State, e, entityNames)
			if e.Deleted || e.MergedInto != "" {
				src.Tombstoned = true
			}
			if len(in.Tombstones) > 0 && matchesAnyLineageTombstone(e.LedgerRef, evidenceIDs(in.State, e), entryTexts(e), in.Tombstones) {
				src.Tombstoned = true
			}
			sources = append(sources, src)
		}
		sources = append(sources, recallSourcesFromContactsAndGraph(in.State, entityNames, in.Tombstones)...)
	}

	sources = append(sources, recallSourcesFromOverview(in.Overview, in.Tombstones)...)
	sources = append(sources, recallSourcesFromPortrait(in.Portrait, in.Tombstones)...)
	sources = append(sources, recallSourcesFromLedger(in.Ledger, in.Tombstones)...)
	sources = append(sources, recallSourcesFromStances(in.Stances, in.Tombstones)...)

	return memsrc.BuildRecallIndex(sources, opts)
}

func recallSourceFromEntry(st *store.State, e *entry.Entry) memsrc.RecallSource {
	return recallSourceFromEntryWithLookup(st, e, buildRecallEntityNameLookup(st))
}

func recallSourceFromEntryWithLookup(st *store.State, e *entry.Entry, entityNames map[string][]string) memsrc.RecallSource {
	bodyText := strings.TrimSpace(e.Text)
	if e.User != nil && strings.TrimSpace(e.User.Text) != "" {
		bodyText = strings.TrimSpace(e.User.Text)
	}
	if e.Facet == entry.People && e.Person != "" && bodyText != "" {
		if names := entityNames[strings.ToLower(strings.TrimSpace(e.Person))]; len(names) > 0 {
			primary := names[0]
			if primary != "" && !strings.Contains(strings.ToLower(bodyText), strings.ToLower(primary)) {
				bodyText = primary + ": " + bodyText
			}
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
	dom := strings.TrimSpace(e.Domain)
	switch {
	case hasHealthCategorySlice(cats) || isHealthSpaceSlug(e.OriginSpace):
		dom = memsrc.WireDomainHealth
	case hasSensitiveLifeCategorySlice(cats) || (dom == "" && isLifeSpaceSlug(e.OriginSpace)):
		// Sensitive personal categories (legal_id, finance, relationships, emotion)
		// belong strictly to the owner-private life domain even if legacy data
		// tagged Domain="work".
		dom = memsrc.WireDomainLife
	}

	src := memsrc.RecallSource{
		ID:           e.ID,
		Facet:        string(e.Facet),
		MemoryClass:  string(e.MemoryClassV06),
		Text:         bodyText,
		Situation:    e.Situation,
		Choice:       e.Choice,
		Fix:          e.Fix,
		Pitfall:      e.Pitfall,
		Object:       e.Object,
		Domain:       dom,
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
		Durable:      e.Status == entry.Stable && !e.Inferred && !e.ReportedOnly,
		CounterCount: len(e.Counters),
	}
	// Prefer the v0.6 class; fall back to the legacy MemoryClass only when the
	// v0.6 field is absent. The condition must test the projected value, not
	// the legacy field.
	if src.MemoryClass == "" {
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
	src.Categories = cats

	userEvidence, hasAgentEvidence := false, false
	var sessionClasses []string
	evs := st.EntryEvidence(e)
	if len(evs) == 0 && len(e.Members) > 0 && st != nil {
		// Class/cluster entries store their evidence on direct member entries;
		// resolve direct members so evidence count, speaker checks, and session
		// class blacklists apply accurately.
		for _, mid := range e.Members {
			if me := st.Entries[mid]; me != nil {
				evs = append(evs, st.EntryEvidence(me)...)
			}
		}
	}
	if len(evs) > src.Count {
		src.Count = len(evs)
	}
	var extraDays []string
	for _, ev := range evs {
		if ev.Role == "user" || ev.Who == entry.WhoSelf {
			userEvidence = true
		}
		if ev.Role == "assistant" || ev.Role == "agent" || ev.Role == "agent_draft" || strings.EqualFold(strings.TrimSpace(ev.Speaker), "agent") {
			hasAgentEvidence = true
		}
		if sc := string(ev.SessionClass); sc != "" {
			sessionClasses = append(sessionClasses, sc)
		}
		if ev.Day != "" && len(src.ActiveDays) < 2 {
			extraDays = append(extraDays, ev.Day)
		}
	}
	if len(extraDays) > 0 {
		mergedDays := make([]string, 0, len(src.ActiveDays)+len(extraDays))
		mergedDays = append(mergedDays, src.ActiveDays...)
		mergedDays = append(mergedDays, extraDays...)
		src.ActiveDays = mergedDays
	}
	src.SpeakerUser = userEvidence
	src.AssistantOnly = hasAgentEvidence && !userEvidence && e.User == nil
	// Preserve evidence session classes so the Gate 3 dispatched/meta/scheduled
	// blacklist in the projection actually sees them.
	src.SessionClasses = sessionClasses

	// Tool scope / error signature derivation for the narrowed pitfall family.
	if scope := deriveRecallToolScope(e); scope != "" {
		src.ToolScope = scope
		src.ErrorSigs = deriveRecallErrorSigs(e)
	} else if e.Facet == entry.Tools && !isPersonaMCPEntry(e) && (strings.TrimSpace(src.Text) != "" || strings.TrimSpace(src.Fix) != "") {
		// Operational environment procedures without a narrow cli:/host:/shell:/runtime:
		// O(1) tool-error scope participate in turn_open recall as rule_scoped
		// through the same six safety gates (without entering the O(1) error index).
		src.Kind = memsrc.RecallKindRuleScoped
		if strings.TrimSpace(src.Text) == "" {
			src.Text = strings.TrimSpace(src.Fix)
		}
	}
	// Prose workflow principles without structured Steps or explicit step
	// separators participate as scoped rules through the same six safety gates
	// instead of being discarded for lacking arrow syntax.
	if e.Facet == entry.Workflow && len(src.Steps) == 0 && !hasMultiStepSeparator(firstNonEmptyStr(src.Choice, src.Text)) {
		src.Kind = memsrc.RecallKindRuleScoped
	}
	src.Entities = deriveRecallEntitiesWithLookup(e, entityNames)
	return src
}

func hasMultiStepSeparator(raw string) bool {
	if raw == "" {
		return false
	}
	for _, sep := range []string{" -> ", string(rune(0x2192)), string(rune(0xff1b)), "; ", "\n"} {
		if strings.Contains(raw, sep) {
			return true
		}
	}
	return false
}

func isPersonaMCPEntry(e *entry.Entry) bool {
	if e == nil {
		return false
	}
	for _, s := range []string{e.Object, e.Type, e.Impact.Object, e.Pitfall, e.Text} {
		if s == "" {
			continue
		}
		if memsrc.ContainsQueryTokenFold(s, "mcp:persona") ||
			memsrc.ContainsQueryTokenFold(s, "persona_tool") ||
			memsrc.ContainsQueryTokenFold(s, "report_to_supervisor") {
			return true
		}
	}
	for _, sc := range e.Scopes {
		if memsrc.ContainsQueryTokenFold(sc.Name, "mcp:persona") {
			return true
		}
	}
	return false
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
// four allowed families. It scans every anchor (and the pitfall text) for the
// Persona MCP blacklist first, then prefers an explicit family-prefixed scope
// and only falls back to conservative family inference. It never fabricates a
// scope for Persona's own MCP tools or for anchor-free prose.
func deriveRecallToolScope(e *entry.Entry) string {
	// Structured anchors only: free-text Pitfall must never be treated as a
	// scope token (it can contain phrases like "cli: something failed").
	structured := []string{e.Object, e.Type, e.Impact.Object}
	for _, sc := range e.Scopes {
		if sc.Kind == entry.ScopeObject {
			structured = append(structured, sc.Name)
		}
	}

	// Persona MCP blacklist is checked over structured anchors AND pitfall text
	// (a protocol error may only appear in the pitfall). This short-circuits
	// before any prefix matching so a persona error cannot synthesize a scope.
	allText := strings.ToLower(strings.Join(append(append([]string{}, structured...), e.Pitfall), " "))
	personaError := strings.Contains(allText, "mcp:persona") ||
		strings.Contains(allText, "persona_tool") ||
		strings.Contains(allText, "report_to_supervisor")
	if personaError {
		return ""
	}

	// Pass 1: explicit family-prefixed structured scopes, normalized to one token.
	for _, c := range structured {
		tok := normalizeScopeToken(c)
		if tok == "" || memsrc.IsBlacklistedToolScope(tok) {
			continue
		}
		for _, fam := range []string{"cli:", "host:", "shell:", "runtime:"} {
			if strings.HasPrefix(tok, fam) && len(tok) > len(fam) {
				return tok
			}
		}
	}

	// Pass 2: conservative family inference from structured anchors only.
	blob := strings.ToLower(strings.Join(structured, " "))
	switch {
	case strings.Contains(blob, "ssh") || strings.Contains(blob, "remote host") || strings.Contains(blob, "host-"):
		return "host:" + firstAnchorToken(structured)
	case strings.Contains(blob, "docker") || strings.Contains(blob, "container") || strings.Contains(blob, "podman"):
		return "runtime:" + firstAnchorToken(structured)
	case strings.Contains(blob, "zsh") || strings.Contains(blob, "bash") || strings.Contains(blob, "heredoc") || strings.Contains(blob, "alias"):
		return "shell:" + firstAnchorToken(structured)
	case strings.Contains(blob, "git"):
		return "cli:git"
	}
	return ""
}

// normalizeScopeToken lower-cases an anchor and collapses it to a single
// allowed token (family prefixes and [a-z0-9._:-]).
func normalizeScopeToken(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == ':' || r == '_' || r == '.' || r == '-':
			b.WriteRune(r)
		case r == ' ' || r == '\t':
			b.WriteByte('-')
		default:
			// Drop punctuation / path separators that are not scope tokens.
		}
	}
	return strings.Trim(b.String(), ":-._-")
}

func firstAnchorToken(candidates []string) string {
	for _, c := range candidates {
		c = normalizeScopeToken(c)
		if c != "" && len(c) <= 48 && !strings.Contains(c, ":") {
			return c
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
	return deriveRecallEntitiesWithLookup(e, nil)
}

func deriveRecallEntitiesWithLookup(e *entry.Entry, entityNames map[string][]string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(v string) {
		v = strings.ToLower(strings.TrimSpace(v))
		if v == "" || seen[v] || isOpaqueRefToken(v) {
			return
		}
		seen[v] = true
		out = append(out, v)
	}
	addWithResolved := func(v string) {
		add(v)
		key := strings.ToLower(strings.TrimSpace(v))
		for _, alias := range entityNames[key] {
			add(alias)
		}
	}
	addWithResolved(e.Object)
	addWithResolved(e.Subject)
	addWithResolved(e.Target)
	addWithResolved(e.Person)
	addWithResolved(e.Impact.Object)
	for _, sc := range e.Scopes {
		name := strings.TrimSpace(sc.Name)
		if name == "" {
			continue
		}
		kind := strings.ToLower(strings.TrimSpace(string(sc.Kind)))
		if kind != "" && kind != "global" {
			scoped := kind + ":" + name
			addWithResolved(scoped)
		}
		addWithResolved(name)
	}
	for _, p := range e.ObservedSceneTypes {
		add(p)
	}
	if sp := strings.TrimSpace(e.OriginSpace); sp != "" {
		add("space:" + sp)
	}
	return out
}

// buildRecallEntityNameLookup builds a read-only map from canonical entity keys
// (e.g. "person:<id>", "project:<id>", graph node IDs) to display names and
// aliases so name-based queries resolve against structured references.
func buildRecallEntityNameLookup(st *store.State) map[string][]string {
	if st == nil {
		return nil
	}
	out := map[string][]string{}
	addNames := func(key string, names ...string) {
		key = strings.ToLower(strings.TrimSpace(key))
		if key == "" {
			return
		}
		cur := out[key]
		for _, n := range names {
			n = strings.TrimSpace(n)
			if n == "" {
				continue
			}
			dup := false
			for _, existing := range cur {
				if strings.EqualFold(existing, n) {
					dup = true
					break
				}
			}
			if !dup {
				cur = append(cur, n)
			}
		}
		if len(cur) > 0 {
			out[key] = cur
		}
	}
	for k, c := range st.Contacts {
		if c == nil || c.Manual == "removed" || c.PortraitTier == "excluded" {
			continue
		}
		names := append([]string{c.Name}, c.Aliases...)
		addNames(k, names...)
		if c.Person != "" {
			addNames(c.Person, names...)
		}
	}
	if st.Exits != nil {
		for _, pr := range st.Exits.Projects {
			names := append([]string{pr.Name}, pr.Aliases...)
			if pr.ID != "" {
				addNames("project:"+pr.ID, names...)
				addNames(pr.ID, names...)
			}
		}
	}
	if st.Graph != nil {
		for id, n := range st.Graph.Nodes {
			if n == nil || n.MergedInto != "" || n.Status == "not_entity" {
				continue
			}
			names := make([]string, 0, 1+len(n.Aliases))
			if n.Name != "" {
				names = append(names, n.Name)
			}
			for _, al := range n.Aliases {
				if al.Name != "" {
					names = append(names, al.Name)
				}
			}
			addNames(id, names...)
			for _, ref := range n.Refs {
				addNames(ref, names...)
			}
		}
	}
	return out
}

// recallSourcesFromContactsAndGraph projects active non-health graph relations
// and contact summaries into the shared entity_fact / person_profile pools.
func recallSourcesFromContactsAndGraph(st *store.State, entityNames map[string][]string, tombstones []entry.LineageTombstone) []memsrc.RecallSource {
	if st == nil || st.Graph == nil || len(st.Graph.Assertions) == 0 {
		return nil
	}
	g := st.Graph
	ids := make([]string, 0, len(g.Assertions))
	for id := range g.Assertions {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	nodeLabel := func(nodeID string) (string, []string) {
		resID := g.Resolve(nodeID)
		n := g.Nodes[resID]
		if n == nil || n.Status == "not_entity" {
			return "", nil
		}
		names := make([]string, 0, 2+len(n.Aliases))
		if n.Name != "" {
			names = append(names, n.Name)
		}
		for _, al := range n.Aliases {
			if al.Name != "" {
				names = append(names, al.Name)
			}
		}
		for _, ref := range n.Refs {
			if !isOpaqueRefToken(ref) {
				names = append(names, ref)
			}
			for _, extra := range entityNames[strings.ToLower(strings.TrimSpace(ref))] {
				if !isOpaqueRefToken(extra) {
					names = append(names, extra)
				}
			}
		}
		label := strings.TrimSpace(n.Name)
		if label == "" && len(names) > 0 {
			label = names[0]
		}
		return label, names
	}

	var out []memsrc.RecallSource
	for _, id := range ids {
		a := g.Assertions[id]
		if a == nil || a.Status != "active" {
			continue
		}
		pred := strings.TrimSpace(a.P)
		if pred == "" || strings.EqualFold(pred, "collaborates_with") || isHealthPredicateOrAttrs(pred, a.Attrs) {
			continue
		}
		sLabel, sNames := nodeLabel(a.S)
		oLabel, oNames := nodeLabel(a.O)
		if sLabel == "" || oLabel == "" {
			continue
		}
		text := sLabel + " " + pred + " " + oLabel
		if role := strings.TrimSpace(a.Attrs["role"]); role != "" {
			text += " (" + role + ")"
		}
		if len(tombstones) > 0 && matchesAnyLineageTombstone(a.ID, nil, []string{text}, tombstones) {
			continue
		}
		dom := memsrc.WireDomainGeneral
		taskType := ""
		if isPersonalRelationPredicate(pred) {
			dom = memsrc.WireDomainLife
			taskType = "personal_affair"
		}
		kind := memsrc.RecallKindEntityFact
		sNode := g.Nodes[g.Resolve(a.S)]
		oNode := g.Nodes[g.Resolve(a.O)]
		if (sNode != nil && sNode.Type == "person") || (oNode != nil && oNode.Type == "person") {
			if isPersonalRelationPredicate(pred) {
				kind = memsrc.RecallKindPersonProfile
			}
		}
		ents := make([]string, 0, len(sNames)+len(oNames)+1)
		ents = append(ents, sNames...)
		ents = append(ents, oNames...)
		ents = append(ents, pred)
		confirmed := a.Source == "user" || a.Source == "kb_import" || a.Confidence == "high"
		count := len(a.Evidence)
		if count == 0 {
			count = 1
		}
		out = append(out, memsrc.RecallSource{
			ID:         "graph:" + a.ID,
			Kind:       kind,
			Facet:      "world",
			Text:       text,
			Domain:     dom,
			TaskType:   taskType,
			LineageKey: a.ID,
			SourceRef:  "contact:graph",
			UpdatedAt:  firstNonEmptyStr(a.Observed, a.ValidFrom),
			LastDay:    firstNonEmptyStr(a.Observed, a.ValidFrom),
			Count:      count,
			Confirmed:  confirmed,
			Entities:   ents,
		})
	}
	return out
}

func recallSourcesFromOverview(ov *overview.State, tombstones []entry.LineageTombstone) []memsrc.RecallSource {
	if ov == nil || len(ov.Patterns) == 0 {
		return nil
	}
	ids := make([]string, 0, len(ov.Patterns))
	for id := range ov.Patterns {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	out := make([]memsrc.RecallSource, 0, len(ids))
	for _, id := range ids {
		p := ov.Patterns[id]
		if p == nil || !p.Used() || p.Withdrawn != "" {
			continue
		}
		if hasHealthCategorySlice(p.Categories) || isHealthSpaceSlug(p.OriginSpace) {
			continue
		}
		text := overviewPatternText(p)
		if text == "" {
			continue
		}
		if len(tombstones) > 0 && matchesAnyLineageTombstone(p.ID, p.EvidenceIDs, []string{text, p.Choice}, tombstones) {
			continue
		}
		kind := memsrc.RecallKindStanceTension
		switch p.KindOf() {
		case overview.KindContract:
			kind = memsrc.RecallKindRuleScoped
		case overview.KindProfileCore:
			kind = memsrc.RecallKindPersonProfile
		case overview.KindOpsRunbook:
			kind = memsrc.RecallKindRuleScoped
		default:
			kind = memsrc.RecallKindStanceTension
		}
		dom := inferBroadDomainFromMeta(p.OriginSpace, p.Categories, "")
		if dom == memsrc.WireDomainHealth {
			continue
		}
		ents := make([]string, 0, len(p.Subjects)+3)
		ents = append(ents, p.Subjects...)
		if p.Dimension != "" {
			ents = append(ents, "dim:"+p.Dimension)
		}
		if p.OriginSpace != "" {
			ents = append(ents, "space:"+p.OriginSpace)
		}
		count := p.SourcesCount
		if p.ScenesCount > count {
			count = p.ScenesCount
		}
		if count < 2 {
			count = 2
		}
		out = append(out, memsrc.RecallSource{
			ID:           "ov:" + p.ID,
			Kind:         kind,
			Facet:        p.Facet,
			Text:         text,
			Situation:    p.Situation,
			Choice:       p.Choice,
			Domain:       dom,
			OriginSpace:  p.OriginSpace,
			Categories:   p.Categories,
			TaskType:     overviewPatternTaskType(p, dom),
			TaskHint:     firstNonEmptyStr(p.Situation, p.Dimension, p.RuleType),
			LineageKey:   p.ID,
			SourceRef:    "overview:" + p.KindOf(),
			UpdatedAt:    firstNonEmptyStr(p.UpdatedAt, p.LastEvidence),
			LastDay:      p.LastEvidence,
			ActiveDays:   p.ActiveWeeks,
			Sessions:     count,
			Count:        count,
			CounterCount: len(p.CounterIDs),
			Confirmed:    p.Lifecycle == overview.Core || p.Rooted || p.Hard,
			Entities:     ents,
		})
	}
	return out
}

func recallSourcesFromPortrait(pt *portrait.Portrait, tombstones []entry.LineageTombstone) []memsrc.RecallSource {
	if pt == nil || len(pt.Sections) == 0 {
		return nil
	}
	var out []memsrc.RecallSource
	for _, sec := range pt.Sections {
		dim := strings.ToLower(strings.TrimSpace(sec.Dimension))
		// Hard wall: health_lifestyle never enters recall index.
		if dim == entry.PortraitDimHealthLifestyle || strings.Contains(dim, "health") {
			continue
		}
		kind, defaultDom, defaultTaskType := portraitDimensionMapping(dim)
		if kind == "" {
			continue
		}
		for _, cl := range sec.Claims {
			if cl.Status != entry.PortraitStatusConfirmed {
				continue
			}
			if hasHealthCategorySlice(cl.Categories) || isHealthSpaceSlug(cl.OriginSpace) {
				continue
			}
			text := cl.Shown()
			if text == "" {
				continue
			}
			lineage := firstNonEmptyStr(cl.LedgerRef, cl.ID)
			if len(tombstones) > 0 && matchesAnyLineageTombstone(lineage, cl.EvidenceIDs, []string{text}, tombstones) {
				continue
			}
			dom := defaultDom
			if isLifeSpaceSlug(cl.OriginSpace) {
				dom = memsrc.WireDomainLife
			}
			ents := make([]string, 0, len(cl.Subjects)+2)
			ents = append(ents, cl.Subjects...)
			ents = append(ents, "dim:"+dim)
			if cl.OriginSpace != "" {
				ents = append(ents, "space:"+cl.OriginSpace)
			}
			out = append(out, memsrc.RecallSource{
				ID:          "pt:" + cl.ID,
				Kind:        kind,
				Facet:       "persona",
				Text:        text,
				Domain:      dom,
				OriginSpace: cl.OriginSpace,
				Categories:  cl.Categories,
				TaskType:    defaultTaskType,
				TaskHint:    dim,
				LineageKey:  lineage,
				SourceRef:   "portrait:" + dim,
				UpdatedAt:   cl.UpdatedAt,
				LastDay:     cl.UpdatedAt,
				Count:       2,
				Sessions:    2,
				Confirmed:   true,
				UserEdited:  cl.UserEdit != nil,
				Entities:    ents,
			})
		}
	}
	return out
}

func recallSourcesFromLedger(led *ledger.State, tombstones []entry.LineageTombstone) []memsrc.RecallSource {
	if led == nil || len(led.Rules) == 0 {
		return nil
	}
	ids := make([]string, 0, len(led.Rules))
	for id := range led.Rules {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	out := make([]memsrc.RecallSource, 0, len(ids))
	for _, id := range ids {
		r := led.Rules[id]
		if r == nil || r.MergedInto != "" || !r.Status.StandingEligible() {
			continue
		}
		if hasHealthCategorySlice(r.Categories) || isHealthSpaceSlug(r.OriginSpace) {
			continue
		}
		text := r.EffectiveText()
		if text == "" {
			continue
		}
		if sit := strings.TrimSpace(r.Situation); sit != "" && !strings.Contains(strings.ToLower(text), strings.ToLower(sit)) {
			text = sit + ": " + text
		}
		if len(tombstones) > 0 && matchesAnyLineageTombstone(r.ID, r.EvidenceIDs, []string{text, r.Text}, tombstones) {
			continue
		}
		kind := memsrc.RecallKindRuleScoped
		if r.Kind == ledger.KindPrinciple {
			kind = memsrc.RecallKindStanceTension
		}
		dom := inferBroadDomainFromMeta(r.OriginSpace, r.Categories, r.Scope)
		if dom == memsrc.WireDomainHealth {
			continue
		}
		ents := make([]string, 0, len(r.Subjects)+len(r.ScenarioTags)+2)
		ents = append(ents, r.Subjects...)
		ents = append(ents, r.ScenarioTags...)
		if sc := strings.TrimSpace(r.Scope); sc != "" && sc != "global" {
			ents = append(ents, sc)
			if _, rest, ok := strings.Cut(sc, ":"); ok && rest != "" {
				ents = append(ents, rest)
			}
		}
		if r.OriginSpace != "" {
			ents = append(ents, "space:"+r.OriginSpace)
		}
		count := r.EvidenceCount
		if count < 2 {
			count = 2
		}
		confirmed := r.Status == ledger.StatusHard || r.ConfirmedBy == "user" || r.ConfirmedBy == "seed" || r.UserEdited
		out = append(out, memsrc.RecallSource{
			ID:           "led:" + r.ID,
			Kind:         kind,
			Facet:        "interaction",
			Text:         text,
			Situation:    r.Situation,
			Domain:       dom,
			OriginSpace:  r.OriginSpace,
			Categories:   r.Categories,
			TaskHint:     firstNonEmptyStr(r.Situation, string(r.Kind)),
			LineageKey:   r.ID,
			SourceRef:    "ledger:" + firstNonEmptyStr(r.Scope, "global"),
			UpdatedAt:    r.LastEvidenceAt,
			LastDay:      r.LastEvidenceAt,
			ActiveDays:   r.DistinctDays,
			Sessions:     count,
			Count:        count,
			CounterCount: r.CounterCount,
			Confirmed:    confirmed,
			UserEdited:   r.UserEdited,
			Entities:     ents,
		})
	}
	return out
}

func recallSourcesFromStances(st *stance.State, tombstones []entry.LineageTombstone) []memsrc.RecallSource {
	if st == nil || len(st.Records) == 0 {
		return nil
	}
	ids := make([]string, 0, len(st.Records))
	for id := range st.Records {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	var out []memsrc.RecallSource
	for _, id := range ids {
		rec := st.Records[id]
		if rec == nil || rec.Status != stance.StatusActive {
			continue
		}
		if !rec.HasVerifiedSelfSource() || rec.IsStaleOnly() {
			continue
		}
		if strings.EqualFold(rec.Domain, stance.DomainHealth) || isHealthSpaceSlug(rec.OriginSpace) {
			continue
		}
		summary := strings.TrimSpace(rec.StanceSummary)
		if summary == "" {
			continue
		}
		text := summary
		if topic := strings.TrimSpace(rec.Topic); topic != "" && !strings.Contains(strings.ToLower(summary), strings.ToLower(topic)) {
			text = topic + ": " + summary
		}
		if rp := strings.TrimSpace(rec.ReasoningPrinciple); rp != "" && len(text)+len(rp)+3 <= memsrc.RecallMaxItemTextBytes {
			text += " | " + rp
		}
		if len(tombstones) > 0 && matchesAnyLineageTombstone(rec.ID, nil, []string{text, summary}, tombstones) {
			continue
		}
		dom := strings.ToLower(strings.TrimSpace(rec.Domain))
		if dom == "" {
			dom = memsrc.WireDomainGeneral
		}
		tt := "open_deliberation"
		if dom == memsrc.WireDomainLife {
			tt = "personal_affair"
		}
		ents := make([]string, 0, 1+len(rec.TopicAliases)+len(rec.Projects)+len(rec.Entities))
		if rec.Topic != "" {
			ents = append(ents, rec.Topic)
		}
		ents = append(ents, rec.TopicAliases...)
		for _, pr := range rec.Projects {
			if pr != "" {
				ents = append(ents, "project:"+pr, pr)
			}
		}
		ents = append(ents, rec.Entities...)
		out = append(out, memsrc.RecallSource{
			ID:          "st:" + rec.ID,
			Kind:        memsrc.RecallKindStanceTension,
			Facet:       "judgement",
			Text:        text,
			Domain:      dom,
			OriginSpace: rec.OriginSpace,
			TaskType:    tt,
			TaskHint:    rec.Topic,
			LineageKey:  rec.ID,
			SourceRef:   "stance:" + firstNonEmptyStr(rec.Layer, stance.LayerStance),
			UpdatedAt:   rec.UpdatedAt,
			LastDay:     rec.UpdatedAt,
			Count:       max(len(rec.SourceRefs), 2),
			Sessions:    max(len(rec.SourceRefs), 2),
			Confirmed:   rec.Confidence == stance.ConfidenceHigh || rec.Confidence == stance.ConfidenceMedium,
			SpeakerUser: true,
			Entities:    ents,
		})
	}
	return out
}

func portraitDimensionMapping(dim string) (kind, domain, taskType string) {
	switch dim {
	case entry.PortraitDimThinkingDecision, entry.PortraitDimValuesBeliefs:
		return memsrc.RecallKindStanceTension, memsrc.WireDomainGeneral, "open_deliberation"
	case entry.PortraitDimGuardrails:
		return memsrc.RecallKindRuleScoped, memsrc.WireDomainGeneral, ""
	case entry.PortraitDimCommunicationCognition:
		return memsrc.RecallKindPersonProfile, memsrc.WireDomainGeneral, "open_deliberation"
	case entry.PortraitDimIdentityStage:
		return memsrc.RecallKindPersonProfile, memsrc.WireDomainGeneral, ""
	case entry.PortraitDimNonWorkInterests, entry.PortraitDimRelationshipsFamily, entry.PortraitDimEmotionStress:
		// Private life profiles are strictly query/entity-driven; never stamp
		// a blanket task_type that would drag unrelated personal items in.
		return memsrc.RecallKindPersonProfile, memsrc.WireDomainLife, ""
	case entry.PortraitDimFinanceLegal:
		return memsrc.RecallKindEntityFact, memsrc.WireDomainLife, ""
	default:
		return "", "", ""
	}
}

func overviewPatternText(p *overview.Pattern) string {
	if t := strings.TrimSpace(p.Text); t != "" {
		return t
	}
	if c := strings.TrimSpace(p.Choice); c != "" {
		if s := strings.TrimSpace(p.Situation); s != "" {
			return s + ": " + c
		}
		return c
	}
	if len(p.Poles) > 0 {
		var parts []string
		for _, pole := range p.Poles {
			if w := strings.TrimSpace(pole.When); w != "" && strings.TrimSpace(pole.Choice) != "" {
				parts = append(parts, w+" -> "+strings.TrimSpace(pole.Choice))
			}
		}
		return strings.Join(parts, "; ")
	}
	return ""
}

func overviewPatternTaskType(p *overview.Pattern, dom string) string {
	if dom == memsrc.WireDomainLife {
		return "personal_affair"
	}
	switch strings.ToLower(strings.TrimSpace(p.Dimension)) {
	case "decision", "thinking", "communication", "attention", "reaction":
		return "open_deliberation"
	}
	switch strings.ToLower(strings.TrimSpace(p.RuleType)) {
	case "dispatch", "report":
		return "cross_party_coord"
	case "correction":
		return "problem_discovery"
	}
	if p.IsPrinciple() {
		return "open_deliberation"
	}
	return ""
}

func inferBroadDomainFromMeta(originSpace string, cats []string, scope string) string {
	if hasHealthCategorySlice(cats) || isHealthSpaceSlug(originSpace) {
		return memsrc.WireDomainHealth
	}
	if isLifeSpaceSlug(originSpace) {
		return memsrc.WireDomainLife
	}
	for _, c := range cats {
		cl := strings.ToLower(strings.TrimSpace(c))
		switch cl {
		case entry.CatFinance, entry.CatRelationships, entry.CatEmotion, entry.CatLegalID:
			return memsrc.WireDomainLife
		}
	}
	sc := strings.ToLower(strings.TrimSpace(scope))
	if strings.HasPrefix(sc, "project:") || strings.HasPrefix(sc, "runtime:") {
		return memsrc.WireDomainWork
	}
	return memsrc.WireDomainGeneral
}

func hasHealthCategorySlice(cats []string) bool {
	for _, c := range cats {
		cl := strings.ToLower(strings.TrimSpace(c))
		if strings.Contains(cl, "health") || strings.Contains(cl, "medical") {
			return true
		}
	}
	return false
}

func hasSensitiveLifeCategorySlice(cats []string) bool {
	for _, c := range cats {
		switch strings.ToLower(strings.TrimSpace(c)) {
		case entry.CatFinance, entry.CatRelationships, entry.CatEmotion, entry.CatLegalID:
			return true
		}
	}
	return false
}

func isHealthSpaceSlug(space string) bool {
	sl := strings.ToLower(strings.TrimSpace(space))
	return strings.Contains(sl, "health") || strings.Contains(sl, "medical")
}

func isLifeSpaceSlug(space string) bool {
	sl := strings.ToLower(strings.TrimSpace(space))
	return strings.Contains(sl, "life") || strings.Contains(sl, "personal") || strings.Contains(sl, "family")
}

func isHealthPredicateOrAttrs(pred string, attrs map[string]string) bool {
	pl := strings.ToLower(pred)
	if strings.Contains(pl, "health") || strings.Contains(pl, "medical") || strings.Contains(pl, "symptom") || strings.Contains(pl, "diagnos") {
		return true
	}
	for k, v := range attrs {
		kl := strings.ToLower(k)
		vl := strings.ToLower(v)
		if strings.Contains(kl, "health") || strings.Contains(vl, "health") || strings.Contains(vl, "medical") {
			return true
		}
	}
	return false
}

func isPersonalRelationPredicate(pred string) bool {
	pl := strings.ToLower(strings.TrimSpace(pred))
	for _, tok := range []string{"family", "spouse", "wife", "husband", "parent", "child", "sibling", "brother", "sister", "relative", "friend", "alumni", "personal"} {
		if strings.Contains(pl, tok) {
			return true
		}
	}
	return false
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// isOpaqueRefToken filters out machine-generated numeric reference identifiers
// (such as "people/chat-<numeric-id>" or raw 8+-digit account IDs) so short
// numeric tokens in queries never false-match opaque IDs.
func isOpaqueRefToken(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, "people/lark-") || strings.HasPrefix(s, "person:lark-") || strings.HasPrefix(s, "n-") {
		return true
	}
	digits := 0
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			digits++
			if digits >= 8 {
				return true
			}
		} else {
			digits = 0
		}
	}
	return false
}

// QueryLiveRecallCandidates performs a bounded, read-only, zero-disk-IO lookup
// over already-resident live state entries matching the request's explicit
// query terms, entities, or projects using shared IDF rarity scoring. Every
// candidate is projected through memsrc.ProjectRecallSource so all six safety
// gates, privacy walls, and tombstones apply identically to the hot index.
func QueryLiveRecallCandidates(st *store.State, req memsrc.RecallRequest, tombstones []entry.LineageTombstone, opts memsrc.RecallIndexOptions) []memsrc.RecallItem {
	items, _ := QueryLiveRecallCandidatesFromInputs(RecallProjectionInputs{
		State:      st,
		Tombstones: tombstones,
	}, req, opts)
	return items
}

type liveRecallHit struct {
	e     *entry.Entry
	score int
}

// QueryLiveRecallCandidatesFromInputs scans already-resident live state entries
// and in-memory curated sidecars (overview, confirmed non-health portrait,
// active/hard ledger) in two allocation-minimal linear passes:
//   - Pass 1 counts exact unfiltered document frequencies (DF) per query term on
//     the stack (zero per-entry heap allocations) and computes shared IDF weights.
//   - Pass 2 scores only non-zero-weight terms against the same minimum content
//     relevance threshold used by SelectRecallWithStats and retains only Top-32
//     entries in a fixed stack buffer before projecting through the six gates.
//
// Returns both the projected live candidates and the unfiltered RecallCorpusStats
// so SelectRecallWithStats scores hot-index and live items with identical IDF weights.
func QueryLiveRecallCandidatesFromInputs(in RecallProjectionInputs, req memsrc.RecallRequest, opts memsrc.RecallIndexOptions) ([]memsrc.RecallItem, *memsrc.RecallCorpusStats) {
	if in.State == nil && in.Overview == nil && in.Portrait == nil && in.Ledger == nil {
		return nil, nil
	}
	qTerms := memsrc.TokenizeRecallQueryTerms(req.Query)
	if len(qTerms) > 64 {
		qTerms = qTerms[:64]
	}
	var ents []string
	for _, e := range req.Entities {
		if e = strings.ToLower(strings.TrimSpace(e)); len(e) >= 2 && !isOpaqueRefToken(e) {
			ents = append(ents, e)
		}
	}
	var projs []string
	for _, p := range req.Projects {
		if p = strings.ToLower(strings.TrimSpace(p)); len(p) >= 2 && !isOpaqueRefToken(p) {
			dup := false
			for _, e := range ents {
				if e == p {
					dup = true
					break
				}
			}
			if !dup {
				projs = append(projs, p)
			}
		}
	}
	if len(qTerms) == 0 && len(ents) == 0 && len(projs) == 0 {
		return nil, nil
	}

	reqDom := strings.ToLower(strings.TrimSpace(req.Domain))
	allowLife := req.IsOwnerPrivateSpace && reqDom != memsrc.WireDomainWork

	var df [64]int
	var entDF [16]int
	var projDF [16]int
	if len(ents) > len(entDF) {
		ents = ents[:len(entDF)]
	}
	if len(projs) > len(projDF) {
		projs = projs[:len(projDF)]
	}
	totalDocs := 0

	// ---- Pass 1: zero-allocation DF count across unfiltered live corpus ----
	if in.State != nil {
		for _, e := range in.State.Entries {
			text, ok := liveEligibleEntryText(e, allowLife)
			if !ok {
				continue
			}
			totalDocs++
			for i, qt := range qTerms {
				if entryMatchesAnyTerm(e, text, qt.Token) {
					df[i]++
				}
			}
			for i, ent := range ents {
				if entryMatchesAnyTerm(e, text, ent) {
					entDF[i]++
				}
			}
			for i, pr := range projs {
				if entryMatchesAnyTerm(e, text, pr) {
					projDF[i]++
				}
			}
		}
	}
	if in.Overview != nil {
		for _, p := range in.Overview.Patterns {
			text, ok := overviewPatternLiveText(p, allowLife)
			if !ok {
				continue
			}
			totalDocs++
			for i, qt := range qTerms {
				if memsrc.ContainsQueryTokenFold(text, qt.Token) || (p.Situation != "" && memsrc.ContainsQueryTokenFold(p.Situation, qt.Token)) {
					df[i]++
				}
			}
			for i, ent := range ents {
				if memsrc.ContainsQueryTokenFold(text, ent) || (p.Situation != "" && memsrc.ContainsQueryTokenFold(p.Situation, ent)) {
					entDF[i]++
				}
			}
			for i, pr := range projs {
				if memsrc.ContainsQueryTokenFold(text, pr) || (p.Situation != "" && memsrc.ContainsQueryTokenFold(p.Situation, pr)) {
					projDF[i]++
				}
			}
		}
	}
	if in.Portrait != nil {
		for i := range in.Portrait.Sections {
			sec := &in.Portrait.Sections[i]
			dim := strings.ToLower(strings.TrimSpace(sec.Dimension))
			if dim == entry.PortraitDimHealthLifestyle || strings.Contains(dim, "health") {
				continue
			}
			_, defaultDom, _ := portraitDimensionMapping(dim)
			for j := range sec.Claims {
				cl := &sec.Claims[j]
				if cl.Status != entry.PortraitStatusConfirmed {
					continue
				}
				if hasHealthCategorySlice(cl.Categories) || isHealthSpaceSlugFast(cl.OriginSpace) {
					continue
				}
				if (defaultDom == memsrc.WireDomainLife || isLifeSpaceSlugFast(cl.OriginSpace)) && !allowLife {
					continue
				}
				text := cl.Shown()
				if text == "" {
					continue
				}
				totalDocs++
				for k, qt := range qTerms {
					if memsrc.ContainsQueryTokenFold(text, qt.Token) {
						df[k]++
					}
				}
				for k, ent := range ents {
					if memsrc.ContainsQueryTokenFold(text, ent) {
						entDF[k]++
					}
				}
				for k, pr := range projs {
					if memsrc.ContainsQueryTokenFold(text, pr) {
						projDF[k]++
					}
				}
			}
		}
	}
	if in.Ledger != nil {
		for _, r := range in.Ledger.Rules {
			text, ok := ledgerRuleLiveText(r, allowLife)
			if !ok {
				continue
			}
			totalDocs++
			for i, qt := range qTerms {
				if memsrc.ContainsQueryTokenFold(text, qt.Token) || (r.Situation != "" && memsrc.ContainsQueryTokenFold(r.Situation, qt.Token)) {
					df[i]++
				}
			}
			for i, ent := range ents {
				if memsrc.ContainsQueryTokenFold(text, ent) || (r.Situation != "" && memsrc.ContainsQueryTokenFold(r.Situation, ent)) {
					entDF[i]++
				}
			}
			for i, pr := range projs {
				if memsrc.ContainsQueryTokenFold(text, pr) || (r.Situation != "" && memsrc.ContainsQueryTokenFold(r.Situation, pr)) {
					projDF[i]++
				}
			}
		}
	}

	stats := &memsrc.RecallCorpusStats{TotalDocs: totalDocs}
	var allWeights [64]int
	var activeIdx [64]int
	activeN := 0
	if len(qTerms) > 0 {
		stats.TermDF = make([]int, len(qTerms))
		for i := range qTerms {
			stats.TermDF[i] = df[i]
			allWeights[i] = memsrc.RecallTermIDFWeight(df[i], totalDocs)
		}
		if totalDocs >= 500 {
			memsrc.SuppressRecallBigramValleys(qTerms, stats.TermDF, allWeights[:len(qTerms)])
		}
		for i := range qTerms {
			if allWeights[i] > 0 {
				activeIdx[activeN] = i
				activeN++
			}
		}
	}
	var entWeights [16]int
	var entSpecific [16]bool
	if len(ents) > 0 {
		stats.EntityDF = make(map[string]int, len(ents))
		for i, ent := range ents {
			stats.EntityDF[ent] = entDF[i]
			entWeights[i], entSpecific[i] = memsrc.RecallStructuredTermWeight(entDF[i], totalDocs, true)
		}
	}
	var projWeights [16]int
	var projSpecific [16]bool
	if len(projs) > 0 {
		stats.ProjectDF = make(map[string]int, len(projs))
		for i, pr := range projs {
			stats.ProjectDF[pr] = projDF[i]
			projWeights[i], projSpecific[i] = memsrc.RecallStructuredTermWeight(projDF[i], totalDocs, false)
		}
	}
	if activeN == 0 && len(ents) == 0 && len(projs) == 0 {
		return nil, stats
	}
	weightsSlice := allWeights[:len(qTerms)]
	queryBudget := memsrc.RecallQueryIDFBudget(qTerms, weightsSlice, stats.TermDF)
	minFloor := memsrc.RecallMinRelevanceFloor(totalDocs, queryBudget)
	effSlots := memsrc.RecallQueryEffectiveTermCount(qTerms)

	// ---- Pass 2: exact IDF relevance scoring into a fixed stack Top-32 ----
	const maxLiveCandidates = 32
	var top [maxLiveCandidates]liveRecallHit
	topN := 0
	minIdx := 0
	minScore := 0

	if in.State != nil {
		for _, e := range in.State.Entries {
			text, ok := liveEligibleEntryText(e, allowLife)
			if !ok {
				continue
			}
			contentScore := 0
			specificStructuredHits := 0
			for i, ent := range ents {
				if entryMatchesAnyTerm(e, text, ent) {
					contentScore += entWeights[i]
					if entSpecific[i] {
						specificStructuredHits++
					}
				}
			}
			for i, pr := range projs {
				if entryMatchesAnyTerm(e, text, pr) {
					contentScore += projWeights[i]
					if projSpecific[i] {
						specificStructuredHits++
					}
				}
			}
			var bodyMask, anchorMask uint64
			for k := 0; k < activeN; k++ {
				idx := activeIdx[k]
				tok := qTerms[idx].Token
				if entryMatchesAnchorTerm(e, tok) {
					anchorMask |= uint64(1) << uint(idx)
				} else if entryMatchesBodyTerm(e, text, tok) {
					bodyMask |= uint64(1) << uint(idx)
				}
			}
			termScore, distinctHits := memsrc.ScoreRecallTermMasks(qTerms, weightsSlice, bodyMask, anchorMask)
			contentScore += termScore
			if specificStructuredHits == 0 && effSlots >= 4 && distinctHits < 2 {
				continue
			}
			if contentScore < minFloor {
				continue
			}
			// Tiny durability tiebreaker (0..20) that only breaks near-ties.
			score := contentScore
			if e.Status == entry.Stable {
				score += 10
			}
			if e.Pinned || e.User != nil {
				score += 10
			}
			if topN < maxLiveCandidates {
				top[topN] = liveRecallHit{e: e, score: score}
				topN++
				if topN == maxLiveCandidates {
					minIdx = 0
					minScore = top[0].score
					for i := 1; i < topN; i++ {
						if top[i].score < minScore || (top[i].score == minScore && top[i].e.ID > top[minIdx].e.ID) {
							minIdx = i
							minScore = top[i].score
						}
					}
				}
			} else if score > minScore || (score == minScore && e.ID < top[minIdx].e.ID) {
				top[minIdx] = liveRecallHit{e: e, score: score}
				minIdx = 0
				minScore = top[0].score
				for i := 1; i < topN; i++ {
					if top[i].score < minScore || (top[i].score == minScore && top[i].e.ID > top[minIdx].e.ID) {
						minIdx = i
						minScore = top[i].score
					}
				}
			}
		}
	}

	// Sort the <=32 winning entries deterministically.
	winSlice := top[:topN]
	sort.Slice(winSlice, func(i, j int) bool {
		if winSlice[i].score != winSlice[j].score {
			return winSlice[i].score > winSlice[j].score
		}
		return winSlice[i].e.ID < winSlice[j].e.ID
	})

	day := opts.NowDay
	if day == "" {
		day = time.Now().Format("2006-01-02")
	}

	out := make([]memsrc.RecallItem, 0, topN+8)
	// Build a minimal entity-name lookup ONLY for the <=32 winners (no full-contacts map alloc).
	if in.State != nil && topN > 0 {
		winnerNames := buildRecallEntityNameLookupForEntries(in.State, winSlice)
		for _, h := range winSlice {
			src := recallSourceFromEntryWithLookup(in.State, h.e, winnerNames)
			if len(in.Tombstones) > 0 && matchesAnyLineageTombstone(h.e.LedgerRef, evidenceIDs(in.State, h.e), entryTexts(h.e), in.Tombstones) {
				src.Tombstoned = true
			}
			if it, _, ok := memsrc.ProjectRecallSource(src, opts, day); ok {
				out = append(out, it)
			}
		}
	}

	// Score the tiny in-memory sidecars (overview, confirmed non-health portrait,
	// active/hard ledger) with the exact same IDF weights and relevance floor so
	// high-value sidecar claims are never lost to the hot-index 32-item cap.
	scoreTextOK := func(text, anchor string) bool {
		sc := 0
		sHits := 0
		for i, ent := range ents {
			if memsrc.ContainsQueryTokenFold(text, ent) || (anchor != "" && memsrc.ContainsQueryTokenFold(anchor, ent)) {
				sc += entWeights[i]
				if entSpecific[i] {
					sHits++
				}
			}
		}
		for i, pr := range projs {
			if memsrc.ContainsQueryTokenFold(text, pr) || (anchor != "" && memsrc.ContainsQueryTokenFold(anchor, pr)) {
				sc += projWeights[i]
				if projSpecific[i] {
					sHits++
				}
			}
		}
		var bMask, aMask uint64
		for k := 0; k < activeN; k++ {
			idx := activeIdx[k]
			tok := qTerms[idx].Token
			if anchor != "" && memsrc.ContainsQueryTokenFold(anchor, tok) {
				aMask |= uint64(1) << uint(idx)
			} else if memsrc.ContainsQueryTokenFold(text, tok) {
				bMask |= uint64(1) << uint(idx)
			}
		}
		tScore, tHits := memsrc.ScoreRecallTermMasks(qTerms, weightsSlice, bMask, aMask)
		sc += tScore
		if sHits == 0 && effSlots >= 4 && tHits < 2 {
			return false
		}
		return sc >= minFloor
	}

	if in.Overview != nil {
		for _, src := range recallSourcesFromOverview(in.Overview, in.Tombstones) {
			if !scoreTextOK(src.Text, src.TaskHint) {
				continue
			}
			if it, _, ok := memsrc.ProjectRecallSource(src, opts, day); ok {
				out = append(out, it)
			}
		}
	}
	if in.Portrait != nil {
		for _, src := range recallSourcesFromPortrait(in.Portrait, in.Tombstones) {
			if !scoreTextOK(src.Text, src.TaskHint) {
				continue
			}
			if it, _, ok := memsrc.ProjectRecallSource(src, opts, day); ok {
				out = append(out, it)
			}
		}
	}
	if in.Ledger != nil {
		for _, src := range recallSourcesFromLedger(in.Ledger, in.Tombstones) {
			if !scoreTextOK(src.Text, src.TaskHint) {
				continue
			}
			if it, _, ok := memsrc.ProjectRecallSource(src, opts, day); ok {
				out = append(out, it)
			}
		}
	}
	return out, stats
}

func liveEligibleEntryText(e *entry.Entry, allowLife bool) (string, bool) {
	if e == nil || !e.Live() {
		return "", false
	}
	if e.Facet == entry.People && e.User == nil &&
		(e.Inferred || e.ReportedOnly || (e.Part != "" && e.Part != entry.PartFact && e.Part != entry.PartCommitment)) {
		return "", false
	}
	isHealth, isLife := entryHealthOrLifeFast(e)
	if isHealth || (isLife && !allowLife) {
		return "", false
	}
	text := e.Text
	if e.User != nil && e.User.Text != "" {
		text = e.User.Text
	}
	if text == "" {
		switch {
		case e.Fix != "":
			text = e.Fix
		case e.Choice != "":
			text = e.Choice
		case e.TaskHint != "":
			text = e.TaskHint
		case len(e.Steps) > 0:
			text = e.Steps[0]
		default:
			return "", false
		}
	}
	return text, true
}

func entryHealthOrLifeFast(e *entry.Entry) (isHealth, isLife bool) {
	if strings.EqualFold(e.Domain, memsrc.WireDomainHealth) || isHealthSpaceSlugFast(e.OriginSpace) {
		return true, false
	}
	if e.Sensitive != "" {
		if isHealthCatFast(e.Sensitive) {
			return true, false
		}
		if isSensitiveLifeCatFast(e.Sensitive) {
			isLife = true
		}
	}
	for i := range e.Categories {
		name := e.Categories[i].Name
		if name == "" {
			continue
		}
		if isHealthCatFast(name) {
			return true, false
		}
		if isSensitiveLifeCatFast(name) {
			isLife = true
		}
	}
	if !isLife && (strings.EqualFold(e.Domain, memsrc.WireDomainLife) || isLifeSpaceSlugFast(e.OriginSpace)) {
		isLife = true
	}
	return false, isLife
}

func isHealthCatFast(s string) bool {
	return memsrc.ContainsQueryTokenFold(s, "health") || memsrc.ContainsQueryTokenFold(s, "medical")
}

func isHealthSpaceSlugFast(s string) bool {
	if s == "" {
		return false
	}
	return memsrc.ContainsQueryTokenFold(s, "health") || memsrc.ContainsQueryTokenFold(s, "medical")
}

func isLifeSpaceSlugFast(s string) bool {
	if s == "" {
		return false
	}
	return memsrc.ContainsQueryTokenFold(s, "life") ||
		memsrc.ContainsQueryTokenFold(s, "personal") ||
		memsrc.ContainsQueryTokenFold(s, "visa") ||
		memsrc.ContainsQueryTokenFold(s, "family")
}

func isSensitiveLifeCatFast(s string) bool {
	return strings.EqualFold(s, "legal_id") ||
		strings.EqualFold(s, "finance") ||
		strings.EqualFold(s, "relationships") ||
		strings.EqualFold(s, "family") ||
		strings.EqualFold(s, "emotion") ||
		memsrc.ContainsQueryTokenFold(s, "legal") ||
		memsrc.ContainsQueryTokenFold(s, "finance") ||
		memsrc.ContainsQueryTokenFold(s, "relationship")
}

func entryMatchesAnchorTerm(e *entry.Entry, tokLower string) bool {
	if e.TaskHint != "" && memsrc.ContainsQueryTokenFold(e.TaskHint, tokLower) {
		return true
	}
	if e.Object != "" && memsrc.ContainsQueryTokenFold(e.Object, tokLower) {
		return true
	}
	if e.Person != "" && memsrc.ContainsQueryTokenFold(e.Person, tokLower) {
		return true
	}
	for i := range e.Scopes {
		if e.Scopes[i].Name != "" && memsrc.ContainsQueryTokenFold(e.Scopes[i].Name, tokLower) {
			return true
		}
	}
	return false
}

func entryMatchesBodyTerm(e *entry.Entry, text, tokLower string) bool {
	if memsrc.ContainsQueryTokenFold(text, tokLower) {
		return true
	}
	if e.Situation != "" && memsrc.ContainsQueryTokenFold(e.Situation, tokLower) {
		return true
	}
	if e.Choice != "" && memsrc.ContainsQueryTokenFold(e.Choice, tokLower) {
		return true
	}
	if e.Fix != "" && memsrc.ContainsQueryTokenFold(e.Fix, tokLower) {
		return true
	}
	return false
}

func entryMatchesAnyTerm(e *entry.Entry, text, tokLower string) bool {
	return entryMatchesBodyTerm(e, text, tokLower) || entryMatchesAnchorTerm(e, tokLower)
}

func overviewPatternLiveText(p *overview.Pattern, allowLife bool) (string, bool) {
	if p == nil || !p.Used() || p.Withdrawn != "" {
		return "", false
	}
	if hasHealthCategorySlice(p.Categories) || isHealthSpaceSlugFast(p.OriginSpace) {
		return "", false
	}
	dom := inferBroadDomainFromMeta(p.OriginSpace, p.Categories, "")
	if dom == memsrc.WireDomainHealth || (dom == memsrc.WireDomainLife && !allowLife) {
		return "", false
	}
	text := overviewPatternText(p)
	if text == "" {
		return "", false
	}
	return text, true
}

func ledgerRuleLiveText(r *ledger.LedgerRule, allowLife bool) (string, bool) {
	if r == nil || r.MergedInto != "" || !r.Status.StandingEligible() {
		return "", false
	}
	if hasHealthCategorySlice(r.Categories) || isHealthSpaceSlugFast(r.OriginSpace) {
		return "", false
	}
	dom := inferBroadDomainFromMeta(r.OriginSpace, r.Categories, r.Scope)
	if dom == memsrc.WireDomainHealth || (dom == memsrc.WireDomainLife && !allowLife) {
		return "", false
	}
	text := r.EffectiveText()
	if text == "" {
		return "", false
	}
	return text, true
}

func buildRecallEntityNameLookupForEntries(st *store.State, winners []liveRecallHit) map[string][]string {
	if st == nil || len(winners) == 0 || len(st.Contacts) == 0 {
		return nil
	}
	var out map[string][]string
	for _, w := range winners {
		if w.e == nil || w.e.Person == "" {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(w.e.Person))
		if key == "" {
			continue
		}
		if out != nil {
			if _, exists := out[key]; exists {
				continue
			}
		}
		if c := st.Contacts[w.e.Person]; c != nil {
			if out == nil {
				out = make(map[string][]string, 4)
			}
			names := make([]string, 0, 1+len(c.Aliases))
			if c.Name != "" && !isOpaqueRefToken(c.Name) {
				names = append(names, c.Name)
			}
			for _, al := range c.Aliases {
				if al != "" && !isOpaqueRefToken(al) {
					names = append(names, al)
				}
			}
			if len(names) > 0 {
				out[key] = names
			}
		}
	}
	return out
}
