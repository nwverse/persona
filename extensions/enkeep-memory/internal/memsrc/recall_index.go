package memsrc

import (
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
)

var ipRE = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)

// RecallSource is the read-only projection input. It is decoupled from the
// curated entry type so the six quality gates can be tested with synthetic
// English fixtures and the adapter can stay thin. The projection never
// mutates the source entry or cold layer.
type RecallSource struct {
	ID             string
	Kind           string // optional explicit kind; derived from Facet otherwise
	Facet          string
	MemoryClass    string
	Text           string
	Situation      string
	Choice         string
	Fix            string
	Pitfall        string
	Object         string
	Domain         string
	OriginSpace    string
	TaskType       string
	TaskHint       string
	WorkflowKind   string
	Steps          []string
	AntiPatterns   []string
	ToolScope      string
	ErrorSigs      []string
	Entities       []string
	LineageKey     string
	SourceRef      string
	UpdatedAt      string
	LastDay        string
	FirstDay       string
	ActiveDays     []string
	Sessions       int
	Count          int
	UserCorrected  bool
	UserEdited     bool
	Confirmed      bool
	SpeakerUser    bool
	AssistantOnly  bool
	SessionClasses []string
	Origin         string
	Flags          []string
	Rejected       bool
	Tombstoned     bool
	Categories     []string
	CounterCount   int
	AgainstCount   int
	HardRedline    string // optional hard-redline text for the Jaccard conflict gate
}

// RecallIndexOptions tunes the bounded projection.
type RecallIndexOptions struct {
	// FocusOnly keeps the first-batch scope: incident_debug / solution_design
	// workflow cards and the narrowed CLI/host/shell/runtime pitfalls.
	FocusOnly bool
	// WorkflowHardCap / ToolHardCap are the absolute index ceilings.
	WorkflowHardCap int
	ToolHardCap     int
	// FocusWorkflowCap / FocusToolCap are the first-batch curated caps.
	FocusWorkflowCap int
	FocusToolCap     int
	NowDay           string
	HardRedlines     []string
}

// DefaultRecallIndexOptions returns the shard defaults (60/40 hard, 20/15
// first-batch focus).
func DefaultRecallIndexOptions() RecallIndexOptions {
	return RecallIndexOptions{
		FocusOnly:        true,
		WorkflowHardCap:  60,
		ToolHardCap:      40,
		FocusWorkflowCap: 20,
		FocusToolCap:     15,
	}
}

// RecallIndexStats reports projection counts and a conservative heap estimate.
type RecallIndexStats struct {
	WorkflowAdmitted int
	ToolAdmitted     int
	OtherAdmitted    int
	WorkflowRejected map[string]int
	ToolRejected     map[string]int
	EstimatedBytes   int
}

// RecallIndex is the bounded, read-mostly hot projection. Build once after
// Publish; replace atomically. It is safe for concurrent reads.
type RecallIndex struct {
	mu         sync.RWMutex
	items      []RecallItem
	errorIndex map[string][]int
	catalog    RecallCatalogData
	stats      RecallIndexStats
	builtAt    time.Time
	day        string
}

// BuildRecallIndex projects sources through all six hard gates. It never
// touches the cold layer or state.json.
func BuildRecallIndex(sources []RecallSource, opts RecallIndexOptions) *RecallIndex {
	if opts.WorkflowHardCap <= 0 {
		opts.WorkflowHardCap = 60
	}
	if opts.ToolHardCap <= 0 {
		opts.ToolHardCap = 40
	}
	if opts.FocusWorkflowCap <= 0 {
		opts.FocusWorkflowCap = 20
	}
	if opts.FocusToolCap <= 0 {
		opts.FocusToolCap = 15
	}
	day := opts.NowDay
	if day == "" {
		day = time.Now().Format("2006-01-02")
	}

	idx := &RecallIndex{
		errorIndex: map[string][]int{},
		stats: RecallIndexStats{
			WorkflowRejected: map[string]int{},
			ToolRejected:     map[string]int{},
		},
		day:     day,
		builtAt: time.Now(),
	}

	var workflows, tools, others []RecallItem
	for _, src := range sources {
		if src.Tombstoned || src.Rejected {
			idx.stats.WorkflowRejected["tombstone"]++
			idx.stats.ToolRejected["tombstone"]++
			continue
		}
		kind := deriveSourceKind(src)
		switch kind {
		case RecallKindWorkflowCard:
			if it, reason, ok := projectWorkflow(src, opts); ok {
				workflows = append(workflows, it)
			} else {
				idx.stats.WorkflowRejected[reason]++
			}
		case RecallKindToolPitfall:
			if it, reason, ok := projectTool(src, opts, day); ok {
				tools = append(tools, it)
			} else {
				idx.stats.ToolRejected[reason]++
			}
		default:
			if it, ok := projectOther(src, kind); ok {
				others = append(others, it)
			}
		}
	}

	// Capacity gate (gate 6): rank then truncate. Focus mode prioritizes the
	// two first-batch task types.
	workflows = rankProjection(workflows)
	tools = rankProjection(tools)
	wCap := opts.WorkflowHardCap
	tCap := opts.ToolHardCap
	if opts.FocusOnly {
		wCap = opts.FocusWorkflowCap
		tCap = opts.FocusToolCap
	}
	if len(workflows) > wCap {
		idx.stats.WorkflowRejected["capacity"] += len(workflows) - wCap
		workflows = workflows[:wCap]
	}
	if len(tools) > tCap {
		idx.stats.ToolRejected["capacity"] += len(tools) - tCap
		tools = tools[:tCap]
	}

	idx.items = make([]RecallItem, 0, len(workflows)+len(tools)+len(others))
	idx.items = append(idx.items, workflows...)
	idx.items = append(idx.items, tools...)
	idx.items = append(idx.items, others...)
	idx.stats.WorkflowAdmitted = len(workflows)
	idx.stats.ToolAdmitted = len(tools)
	idx.stats.OtherAdmitted = len(others)
	idx.stats.EstimatedBytes = estimateIndexBytes(idx.items)

	// O(1) tool-error inverted index keyed by scope + signature.
	for i := range idx.items {
		it := idx.items[i]
		if NormalizeRecallKind(it.Kind) != RecallKindToolPitfall || it.Triggers == nil {
			continue
		}
		for _, scope := range it.Triggers.ToolScopes {
			sk := strings.ToLower(strings.TrimSpace(scope))
			for _, sig := range it.Triggers.ErrorSigs {
				key := sk + "|" + strings.ToLower(strings.TrimSpace(sig))
				idx.errorIndex[key] = append(idx.errorIndex[key], i)
			}
		}
	}

	idx.catalog = buildCatalogData(workflows, tools, sources)
	return idx
}

// Items returns a copy of the projected items.
func (i *RecallIndex) Items() []RecallItem {
	if i == nil {
		return nil
	}
	i.mu.RLock()
	defer i.mu.RUnlock()
	out := make([]RecallItem, len(i.items))
	copy(out, i.items)
	return out
}

// Stats returns the projection statistics.
func (i *RecallIndex) Stats() RecallIndexStats {
	if i == nil {
		return RecallIndexStats{}
	}
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.stats
}

// Catalog returns the value-free catalog summary data.
func (i *RecallIndex) Catalog() RecallCatalogData {
	if i == nil {
		return RecallCatalogData{}
	}
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.catalog
}

// LookupToolError performs the O(1) precise inverted-index lookup.
func (i *RecallIndex) LookupToolError(scope, sig string) (RecallItem, bool) {
	if i == nil {
		return RecallItem{}, false
	}
	key := strings.ToLower(strings.TrimSpace(scope)) + "|" + strings.ToLower(strings.TrimSpace(sig))
	i.mu.RLock()
	idxs := i.errorIndex[key]
	i.mu.RUnlock()
	if len(idxs) == 0 {
		return RecallItem{}, false
	}
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.items[idxs[0]], true
}

// ---- kind derivation ----

func deriveSourceKind(s RecallSource) string {
	if k := NormalizeRecallKind(s.Kind); ValidRecallKind(k) {
		return k
	}
	switch strings.ToLower(strings.TrimSpace(s.Facet)) {
	case "workflow":
		return RecallKindWorkflowCard
	case "tools":
		return RecallKindToolPitfall
	case "judgement":
		return RecallKindStanceTension
	case "interaction":
		return RecallKindRuleScoped
	case "world":
		return RecallKindEntityFact
	case "persona", "people":
		return RecallKindPersonProfile
	}
	// Memory-class based fallback.
	switch s.MemoryClass {
	case string(entry.ClassWorkflowPolicy):
		return RecallKindWorkflowCard
	case string(entry.ClassEnvProcedure):
		return RecallKindToolPitfall
	case string(entry.ClassPrinciple):
		return RecallKindStanceTension
	}
	return ""
}

// ---- gate 1-6 projection: workflow cards ----

var validTaskTypes = map[string]bool{
	"problem_discovery": true, "solution_design": true, "build_and_ship": true,
	"incident_debug": true, "cross_party_coord": true, "open_deliberation": true,
	"review_and_retro": true, "personal_affair": true,
}

func projectWorkflow(s RecallSource, opts RecallIndexOptions) (RecallItem, string, bool) {
	// Gate 1: structural completeness — >=2 ordered steps and a closed task type.
	steps := cleanSteps(s.Steps)
	if len(steps) < 2 {
		return RecallItem{}, "structure_steps", false
	}
	tt := strings.ToLower(strings.TrimSpace(s.TaskType))
	if tt == "" {
		tt = inferTaskType(s)
	}
	if !validTaskTypes[tt] {
		return RecallItem{}, "structure_task_type", false
	}
	if opts.FocusOnly && tt != "incident_debug" && tt != "solution_design" {
		return RecallItem{}, "focus_task_type", false
	}

	// Gate 3: noise blacklist.
	if reason, bad := workflowNoiseBlacklisted(s); bad {
		return RecallItem{}, reason, false
	}

	// Gate 4: speaker and domain compliance.
	if s.AssistantOnly && !s.UserCorrected && !s.UserEdited {
		return RecallItem{}, "speaker_ai_only", false
	}
	if hasHealthCategory(s.Categories) {
		return RecallItem{}, "domain_health", false
	}
	dom := normalizeDomain(s.Domain)
	if dom == WireDomainLife && tt != "personal_affair" {
		// Life workflow cards stay out of the work-focused first batch but are
		// retained for private-space recall via a non-focus projection.
		if opts.FocusOnly {
			return RecallItem{}, "domain_life_work", false
		}
	}

	// Gate 2: evidence strength.
	confirmed := s.UserCorrected || s.UserEdited || s.Confirmed
	multiScene := len(nonEmptyDays(s.ActiveDays)) >= 2 || s.Sessions >= 2 || s.Count >= 2
	if !confirmed && !multiScene {
		return RecallItem{}, "evidence_weak", false
	}

	// Gate 5: conflict / timeliness.
	if s.AgainstCount > 0 && s.CounterCount > 0 {
		against := float64(s.AgainstCount) / float64(s.CounterCount+s.AgainstCount)
		if against >= 0.3 {
			return RecallItem{}, "conflict_ratio", false
		}
	}
	if conflictsWithHardRedline(s, opts.HardRedlines) {
		return RecallItem{}, "hard_redline_overlap", false
	}

	text := compactWorkflowText(s, steps)
	if len(text) > RecallMaxItemTextBytes {
		text = truncateBytes(text, RecallMaxItemTextBytes)
	}
	it := RecallItem{
		ID:           s.ID,
		Text:         text,
		Status:       "active",
		Domain:       dom,
		Kind:         RecallKindWorkflowCard,
		SubKind:      s.WorkflowKind,
		TaskType:     tt,
		Steps:        steps,
		AntiPatterns: cleanSteps(s.AntiPatterns),
		LineageKey:   firstNonEmpty(s.LineageKey, s.ID),
		SourceRef:    s.SourceRef,
		UpdatedAt:    firstNonEmpty(s.UpdatedAt, s.LastDay),
		Verified:     confirmed,
		Rank:         700,
		TTLPolicy:    "clock_b_durable",
		Triggers: &RecallTriggers{
			TaskTypes: []string{tt},
			TaskHint:  truncateBytes(strings.TrimSpace(s.TaskHint), RecallMaxHintBytes),
			Entities:  normalizeEntities(s.Entities),
		},
	}
	return it, "", true
}

func compactWorkflowText(s RecallSource, steps []string) string {
	hint := strings.TrimSpace(s.TaskHint)
	var b strings.Builder
	if hint != "" {
		b.WriteString("[")
		b.WriteString(hint)
		b.WriteString("] ")
	}
	b.WriteString(strings.Join(steps, " -> "))
	if len(s.AntiPatterns) > 0 {
		b.WriteString(" | avoid: ")
		b.WriteString(strings.Join(cleanSteps(s.AntiPatterns), "; "))
	}
	return b.String()
}

func workflowNoiseBlacklisted(s RecallSource) (string, bool) {
	if isBlacklistedOrigin(s.Origin) {
		return "noise_origin", true
	}
	for _, c := range s.SessionClasses {
		cl := strings.ToLower(strings.TrimSpace(c))
		if cl == "dispatched_task" || cl == "meta_dev" || cl == "scheduled" {
			return "noise_session_class", true
		}
	}
	for _, f := range s.Flags {
		lf := strings.ToLower(f)
		if strings.Contains(lf, "v04_cron_prompt") || strings.Contains(lf, "cron_prompt") {
			return "noise_cron_prompt", true
		}
	}
	if s.Origin == string(entry.OriginAssistantNote) || strings.EqualFold(s.Origin, "assistant_note") {
		// An assistant note is only admissible when the user directly corrected
		// or edited the same entry.
		if !s.UserCorrected && !s.UserEdited {
			return "noise_assistant_note", true
		}
	}
	return "", false
}

// ---- gate 1-6 projection: tool pitfalls ----

var toolErrorHardNoisePatterns = []string{
	"429", "502", "503", "504", "too many requests", "rate limit",
	"timeout", "timed out", "device offline", "peripheral offline",
}

var toolErrorSoftNoisePatterns = []string{
	"connection reset", "network is unreachable", "econnrefused", "no such host",
}

func projectTool(s RecallSource, opts RecallIndexOptions, day string) (RecallItem, string, bool) {
	scope := normalizeToolScope([]string{s.ToolScope})
	// Gate 1: required anchored scope in the narrowed families + explicit fix.
	if scope == "" || isBlacklistedToolScope(scope) {
		return RecallItem{}, "structure_scope", false
	}
	fix := strings.TrimSpace(firstNonEmpty(s.Fix, s.Choice))
	if fix == "" {
		return RecallItem{}, "structure_do_instead", false
	}

	// Gate 3: transient / one-off noise and tombstone lineage. Rate-limit,
	// 5xx and timeout/offline classes are hard blacklisted regardless of
	// session count; they are not durable environment contracts.
	blob := strings.ToLower(s.Text + " " + s.Pitfall + " " + fix)
	for _, p := range toolErrorHardNoisePatterns {
		if strings.Contains(blob, p) {
			return RecallItem{}, "noise_transient", false
		}
	}
	for _, p := range toolErrorSoftNoisePatterns {
		if strings.Contains(blob, p) && !hasDurableAnchor(s) {
			return RecallItem{}, "noise_transient", false
		}
	}
	if isSingleCodeBug(s) && !s.UserCorrected {
		return RecallItem{}, "noise_code_bug", false
	}

	// Gate 4: speaker / domain compliance.
	if s.AssistantOnly && !s.UserCorrected && !s.UserEdited {
		return RecallItem{}, "speaker_ai_only", false
	}
	if hasHealthCategory(s.Categories) {
		return RecallItem{}, "domain_health", false
	}
	if containsSecretPattern(blob) {
		return RecallItem{}, "privacy_secret", false
	}

	// Gate 2: evidence strength.
	confirmed := s.UserCorrected || s.UserEdited
	multiSession := s.Sessions >= 2
	if !confirmed && !multiSession {
		return RecallItem{}, "evidence_weak", false
	}

	// Gate 5: recent validation within 90 days.
	last := firstNonEmpty(s.LastDay, s.UpdatedAt)
	if !withinDays(last, day, 90) {
		return RecallItem{}, "stale_90d", false
	}

	// Rendering cap: single antidote <=256 B.
	text := strings.TrimSpace(firstNonEmpty(s.Pitfall, s.Text))
	if len(text) > 120 {
		text = truncateBytes(text, 120)
	}
	do := truncateBytes(fix, RecallToolErrorItemMaxBytes-len(text)-16)
	it := RecallItem{
		ID:         s.ID,
		Text:       text,
		DoInstead:  do,
		Status:     "active",
		Domain:     normalizeDomain(s.Domain),
		Kind:       RecallKindToolPitfall,
		LineageKey: firstNonEmpty(s.LineageKey, s.ID),
		SourceRef:  s.SourceRef,
		UpdatedAt:  last,
		Verified:   confirmed,
		Rank:       760,
		TTLPolicy:  "rolling_30d",
		Triggers: &RecallTriggers{
			ToolScopes: []string{scope},
			ErrorSigs:  cleanErrorSigs(s.ErrorSigs),
			Entities:   normalizeEntities(s.Entities),
		},
	}
	if renderBytes(it) > RecallToolErrorItemMaxBytes {
		it.DoInstead = truncateBytes(it.DoInstead, RecallToolErrorItemMaxBytes-len(it.Text)-4)
	}
	return it, "", true
}

func projectOther(s RecallSource, kind string) (RecallItem, bool) {
	text := strings.TrimSpace(s.Text)
	if text == "" {
		return RecallItem{}, false
	}
	if hasHealthCategory(s.Categories) {
		return RecallItem{}, false
	}
	it := RecallItem{
		ID:         s.ID,
		Text:       truncateBytes(text, RecallMaxItemTextBytes),
		Status:     "active",
		Domain:     normalizeDomain(s.Domain),
		Kind:       kind,
		SubKind:    s.WorkflowKind,
		LineageKey: firstNonEmpty(s.LineageKey, s.ID),
		SourceRef:  s.SourceRef,
		UpdatedAt:  firstNonEmpty(s.UpdatedAt, s.LastDay),
		Verified:   s.UserCorrected || s.UserEdited || s.Confirmed,
		Rank:       720,
		Triggers: &RecallTriggers{
			Entities: normalizeEntities(s.Entities),
			TaskHint: truncateBytes(strings.TrimSpace(s.TaskHint), RecallMaxHintBytes),
		},
	}
	return it, true
}

// ---- catalog summary (value-free) ----

// RecallCatalogData is the structured, value-free catalog projection. It only
// carries bucket names and counts / slugs, never slot values or private text.
type RecallCatalogData struct {
	WorkflowBuckets []CatalogBucket
	ToolBuckets     []CatalogBucket
	TopProjects     []string
	ProjectCount    int
	KeyPeopleCount  int
	VerifiedStance  int
	PortraitDims    int
}

// CatalogBucket is one named handle with a count.
type CatalogBucket struct {
	Name  string
	Count int
}

func buildCatalogData(workflows, tools []RecallItem, sources []RecallSource) RecallCatalogData {
	wb := map[string]int{}
	for _, it := range workflows {
		tt := it.TaskType
		if tt == "" && it.Triggers != nil && len(it.Triggers.TaskTypes) > 0 {
			tt = it.Triggers.TaskTypes[0]
		}
		if tt != "" {
			wb[catalogTaskLabel(tt)]++
		}
	}
	wd := make([]CatalogBucket, 0, len(wb))
	for k, v := range wb {
		wd = append(wd, CatalogBucket{Name: k, Count: v})
	}
	sort.Slice(wd, func(i, j int) bool { return wd[i].Count > wd[j].Count })

	tb := map[string]int{}
	for _, it := range tools {
		if it.Triggers != nil {
			for _, sc := range it.Triggers.ToolScopes {
				fam := scopeFamily(sc)
				if fam != "" {
					tb[fam]++
				}
			}
		}
	}
	td := make([]CatalogBucket, 0, len(tb))
	for k, v := range tb {
		td = append(td, CatalogBucket{Name: k, Count: v})
	}
	sort.Slice(td, func(i, j int) bool { return td[i].Count > td[j].Count })

	proj := map[string]bool{}
	people, stance, dims := 0, 0, 0
	for _, s := range sources {
		for _, e := range s.Entities {
			if strings.HasPrefix(strings.ToLower(e), "project:") {
				proj[strings.TrimPrefix(strings.ToLower(e), "project:")] = true
			}
		}
		if s.Facet == "people" || s.Kind == RecallKindPersonProfile {
			people++
		}
		if s.Facet == "judgement" && (s.UserCorrected || s.Confirmed) {
			stance++
		}
		if s.Facet == "persona" {
			dims++
		}
	}
	projects := make([]string, 0, len(proj))
	for p := range proj {
		projects = append(projects, p)
	}
	sort.Strings(projects)
	if len(projects) > 6 {
		projects = projects[:6]
	}
	return RecallCatalogData{
		WorkflowBuckets: wd,
		ToolBuckets:     td,
		TopProjects:     projects,
		ProjectCount:    len(proj),
		KeyPeopleCount:  people,
		VerifiedStance:  stance,
		PortraitDims:    dims,
	}
}

func catalogTaskLabel(tt string) string {
	switch tt {
	case "incident_debug":
		return "incident-debug"
	case "solution_design":
		return "solution-design"
	case "problem_discovery":
		return "problem-discovery"
	case "build_and_ship":
		return "build-ship"
	case "cross_party_coord":
		return "cross-party"
	case "open_deliberation":
		return "deliberation"
	case "review_and_retro":
		return "review-retro"
	case "personal_affair":
		return "personal-affair"
	}
	return tt
}

func scopeFamily(scope string) string {
	scope = strings.ToLower(strings.TrimSpace(scope))
	for _, fam := range []string{"cli", "host", "shell", "runtime"} {
		if strings.HasPrefix(scope, fam+":") {
			return fam
		}
	}
	return ""
}

// ---- ranking / capacity ----

func rankProjection(items []RecallItem) []RecallItem {
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Verified != items[j].Verified {
			return items[i].Verified
		}
		if items[i].Rank != items[j].Rank {
			return items[i].Rank > items[j].Rank
		}
		return items[i].ID < items[j].ID
	})
	return items
}

func estimateIndexBytes(items []RecallItem) int {
	total := 0
	for _, it := range items {
		// Conservative per-item overhead (struct + slice/map headers) plus the
		// owned string bytes that actually retain heap.
		total += 192
		total += len(it.ID) + len(it.Text) + len(it.DoInstead) + len(it.LineageKey) + len(it.SourceRef)
		for _, s := range it.Steps {
			total += len(s) + 24
		}
		if it.Triggers != nil {
			total += 128
			for _, group := range [][]string{it.Triggers.TaskTypes, it.Triggers.ToolScopes, it.Triggers.ErrorSigs, it.Triggers.Entities} {
				for _, s := range group {
					total += len(s) + 16
				}
			}
			total += len(it.Triggers.TaskHint)
		}
	}
	return total
}

// ---- small deterministic helpers ----

func cleanSteps(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s != "" {
			out = append(out, truncateBytes(s, 160))
		}
	}
	return out
}

func cleanErrorSigs(in []string) []string {
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, s := range in {
		s = NormalizeErrorSignature(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, truncateBytes(s, 120))
	}
	return out
}

// NormalizeErrorSignature collapses an error string to a compact lower-case
// underscore token signature (alphanumeric runs joined by "_"). It makes the
// O(1) tool_error lookup robust to spaces vs underscores and punctuation.
func NormalizeErrorSignature(raw string) string {
	var b strings.Builder
	prevSep := false
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			b.WriteRune(r)
			prevSep = false
		default:
			if !prevSep && b.Len() > 0 {
				b.WriteByte('_')
				prevSep = true
			}
		}
		if b.Len() >= 96 {
			break
		}
	}
	return strings.Trim(b.String(), "_")
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func nonEmptyDays(in []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, d := range in {
		d = strings.TrimSpace(d)
		if d != "" && !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	return out
}

func normalizeDomain(d string) string {
	switch strings.ToLower(strings.TrimSpace(d)) {
	case "work", "workspace":
		return WireDomainWork
	case "life", "personal":
		return WireDomainLife
	case "health":
		return WireDomainHealth
	default:
		return WireDomainGeneral
	}
}

func hasHealthCategory(cats []string) bool {
	for _, c := range cats {
		cl := strings.ToLower(c)
		if strings.Contains(cl, "health") || strings.Contains(cl, "medical") {
			return true
		}
	}
	return false
}

func isBlacklistedOrigin(o string) bool {
	switch strings.ToLower(strings.TrimSpace(o)) {
	case "dispatched_task", "meta_dev", "scheduled", "cron", "v04_cron_prompt":
		return true
	}
	return false
}

func inferTaskType(s RecallSource) string {
	blob := strings.ToLower(s.Text + " " + s.Situation + " " + s.TaskHint)
	switch {
	case containsAny(blob, "debug", "root cause", "root-cause", "incident", "troubleshoot", "fail", "error"):
		return "incident_debug"
	case containsAny(blob, "design", "architecture", "tradeoff", "trade-off", "plan", "approach"):
		return "solution_design"
	case containsAny(blob, "review", "retro", "postmortem", "retrospective"):
		return "review_and_retro"
	case containsAny(blob, "coord", "align", "stakeholder", "handoff"):
		return "cross_party_coord"
	case containsAny(blob, "build", "ship", "release", "deploy", "implement"):
		return "build_and_ship"
	}
	return ""
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func isSingleCodeBug(s RecallSource) bool {
	blob := strings.ToLower(s.Text + " " + s.Pitfall)
	return containsAny(blob, "syntax error", "compile error", "compilation", "type error", "undefined:", "panic:") &&
		s.Sessions < 2 && !s.UserCorrected
}

func hasDurableAnchor(s RecallSource) bool {
	return strings.TrimSpace(s.Object) != "" || len(s.Entities) > 0 || s.Sessions >= 2 || s.UserCorrected
}

var secretPatterns = []string{
	"api_key=", "apikey=", "secret=", "password=", "passwd=", "token=", "bearer ",
	"-----begin", "/home/", "c:\\users\\",
}

func containsSecretPattern(blob string) bool {
	lower := strings.ToLower(blob)
	for _, p := range secretPatterns {
		if strings.Contains(lower, p) {
			return true
		}
	}
	// Bare IPv4 literal.
	if ipRE.MatchString(blob) {
		return true
	}
	return false
}

func conflictsWithHardRedline(s RecallSource, redlines []string) bool {
	if len(redlines) == 0 {
		return false
	}
	cur := norm.NewBigramSet(s.Text)
	for _, r := range redlines {
		if strings.TrimSpace(r) == "" {
			continue
		}
		if norm.JaccardSetsAtLeast(cur, norm.NewBigramSet(r), RecallDedupJaccard) {
			return true
		}
	}
	return false
}

func withinDays(date, day string, days int) bool {
	date = strings.TrimSpace(date)
	day = strings.TrimSpace(day)
	if date == "" || day == "" {
		return false
	}
	// Accept YYYY-MM-DD prefixes of RFC3339 timestamps.
	if len(date) >= 10 {
		date = date[:10]
	}
	if len(day) >= 10 {
		day = day[:10]
	}
	d1, err1 := time.Parse("2006-01-02", date)
	d2, err2 := time.Parse("2006-01-02", day)
	if err1 != nil || err2 != nil {
		return false
	}
	diff := d2.Sub(d1).Hours() / 24
	return diff >= -1 && diff <= float64(days)
}
