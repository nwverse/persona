package memsrc

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
)

// recallSessionBook tracks per-session anti-repeat state and cumulative
// tool-error budget. It is safe for one session's sequential calls; the
// handler owns a registry keyed by session id and serializes access.
type recallSessionBook struct {
	injected       map[string]struct{}
	lineage        map[string]struct{}
	toolErrorBytes int
}

func newRecallSessionBook() *recallSessionBook {
	return &recallSessionBook{
		injected: map[string]struct{}{},
		lineage:  map[string]struct{}{},
	}
}

// RecallTrace is the deterministic selection trace surfaced in warnings/tests.
type RecallTrace struct {
	Trigger       string
	Candidates    int
	AfterDedup    int
	Selected      int
	RuleOnly      bool
	ElapsedUS     int64
	RejectReasons map[string]int
}

// SelectRecall runs the pure-rule unified pipeline. It never performs model
// calls and is deterministic for a given index/session state. injected holds
// item ids already delivered to this session (gate 1).
func SelectRecall(req RecallRequest, idx *RecallIndex, injected map[string]struct{}, now time.Time) RecallResponse {
	start := time.Now()
	resp := RecallResponse{Items: []RecallItem{}, Warnings: []string{}}
	tr := &RecallTrace{Trigger: req.Trigger, RuleOnly: true, RejectReasons: map[string]int{}}
	if idx == nil {
		resp.Warnings = append(resp.Warnings, "recall_index_unavailable")
		tr.ElapsedUS = time.Since(start).Microseconds()
		resp.TraceID = recallTraceID(req, tr)
		return resp
	}

	trigger := req.Trigger
	if !ValidRecallTrigger(trigger) {
		trigger = RecallTriggerTurnOpen
	}
	req.Trigger = trigger

	// Gate 0: domain hard wall. Health never enters a work/general request;
	// life facts require the private owner space.
	eligible := idx.Items()
	eligible = filterRecallDomain(eligible, req)

	// Explicit expansion path (miss_retry by ids / catalog handle).
	if trigger == RecallTriggerMissRetry && (len(req.ItemIDs) > 0 || strings.TrimSpace(req.CatalogHandle) != "") {
		items := expandRecallExplicit(req, eligible, injected)
		items = finalizeRecallBudget(items, RecallMissRetryTotalBytes, req.TensionActive, false, tr)
		resp.Items = items
		resp.TotalBytes = sumRenderBytes(items)
		tr.Selected = len(items)
		tr.ElapsedUS = time.Since(start).Microseconds()
		resp.TraceID = recallTraceID(req, tr)
		return resp
	}

	var candidates []RecallItem
	switch trigger {
	case RecallTriggerToolError:
		candidates = selectToolError(req, eligible, tr)
		// tool_error is an O(1) precise path: at most one antidote.
		if len(candidates) > 1 {
			candidates = candidates[:1]
		}
	case RecallTriggerPhaseShift:
		candidates = rankRecallCandidates(req, eligible, injected, 12, tr)
	case RecallTriggerMissRetry:
		candidates = rankRecallCandidates(req, eligible, injected, 24, tr)
	default: // turn_open
		candidates = rankRecallCandidates(req, eligible, injected, 24, tr)
	}

	tr.Candidates = len(candidates)

	// Gate 2: lineage + bigram cross-kind dedup.
	candidates = dedupRecallItems(candidates, tr)
	tr.AfterDedup = len(candidates)

	// Gate 1: session anti-repeat (exclude_ids plus the book).
	candidates = filterInjected(candidates, req, injected, tr)

	// Budget arbitration with per-kind quotas and tension downgrade.
	totalCap := recallTotalCap(trigger, req.MaxBytes)
	items := arbitrateRecallBudget(candidates, totalCap, req.TensionActive, trigger == RecallTriggerToolError, tr)

	// tool_error single-item cap and per-session cumulative cap are applied by
	// the handler book; here we enforce the per-item 256 B ceiling.
	if trigger == RecallTriggerToolError {
		items = capToolErrorItems(items)
	}

	resp.Items = items
	resp.TotalBytes = sumRenderBytes(items)
	tr.Selected = len(items)
	tr.ElapsedUS = time.Since(start).Microseconds()
	if tr.ElapsedUS > 5000 {
		// Pure-rule path must stay well under the first-token budget; record a
		// warning only if a pathological index ever violates the <5ms target.
		resp.Warnings = append(resp.Warnings, "recall_rule_slow")
	}
	resp.TraceID = recallTraceID(req, tr)
	return resp
}

// recallTotalCap resolves the per-trigger dynamic total ceiling.
func recallTotalCap(trigger string, override int) int {
	cap := RecallDefaultTotalBytes
	switch trigger {
	case RecallTriggerPhaseShift:
		cap = RecallPhaseShiftTotalBytes
	case RecallTriggerMissRetry:
		cap = RecallMissRetryTotalBytes
	case RecallTriggerToolError:
		cap = RecallToolErrorItemMaxBytes
	}
	if override > 0 {
		if override > RecallDefaultTotalBytes {
			override = RecallDefaultTotalBytes
		}
		if override < 128 {
			override = 128
		}
		cap = override
	}
	return cap
}

func filterRecallDomain(items []RecallItem, req RecallRequest) []RecallItem {
	domain := strings.ToLower(strings.TrimSpace(req.Domain))
	out := make([]RecallItem, 0, len(items))
	for _, it := range items {
		d := strings.ToLower(strings.TrimSpace(it.Domain))
		if d == WireDomainHealth {
			// Health is permanently excluded from automatic recall.
			continue
		}
		if d == WireDomainLife && !req.IsOwnerPrivateSpace {
			continue
		}
		// Work/life hard isolation: a work request never pulls life items.
		if domain == WireDomainWork && d == WireDomainLife {
			continue
		}
		out = append(out, it)
	}
	return out
}

// selectToolError performs the O(1) (scope, signature) precise lookup.
func selectToolError(req RecallRequest, items []RecallItem, tr *RecallTrace) []RecallItem {
	scope := normalizeToolScope(req.ToolScopes)
	sig := strings.ToLower(strings.TrimSpace(req.ErrorSig))
	if scope == "" || sig == "" {
		return nil
	}
	// Persona's own MCP tool protocol/parameter errors are handled platform
	// side and must never enter the long-tail pitfall index.
	if isBlacklistedToolScope(scope) {
		tr.RejectReasons["blacklisted_tool_scope"]++
		return nil
	}
	var best *RecallItem
	bestScore := -1
	for i := range items {
		it := items[i]
		if it.Kind != RecallKindToolPitfall {
			continue
		}
		if !scopeMatches(it, scope) {
			continue
		}
		score := 0
		if errorSigMatches(it, sig) {
			score += 100
		} else if sig != "" && textContainsSig(it, sig) {
			score += 40
		} else {
			continue
		}
		if it.Verified {
			score += 10
		}
		if score > bestScore {
			s := it
			best = &s
			bestScore = score
		}
	}
	if best == nil {
		return nil
	}
	return []RecallItem{*best}
}

// rankRecallCandidates applies deterministic rule scoring and returns at most
// limit candidates, already sorted by score desc.
func rankRecallCandidates(req RecallRequest, items []RecallItem, injected map[string]struct{}, limit int, tr *RecallTrace) []RecallItem {
	wantKinds := normalizeKindFilter(req.Kinds)
	queryTerms := tokenizeRecallQuery(req.Query)
	taskType := strings.ToLower(strings.TrimSpace(req.TaskType))
	scopes := normalizeToolScopes(req.ToolScopes)
	entities := normalizeEntities(req.Entities)
	projects := normalizeEntities(req.Projects)

	type scored struct {
		it    RecallItem
		score int
	}
	rows := make([]scored, 0, len(items))
	for _, it := range items {
		if len(wantKinds) > 0 && !containsString(wantKinds, NormalizeRecallKind(it.Kind)) {
			continue
		}
		if isBlacklistedItem(it) {
			tr.RejectReasons["blacklisted_item"]++
			continue
		}
		s := ruleScore(it, taskType, queryTerms, scopes, entities, projects)
		if s <= 0 {
			// Keep strongly-ranked standing/catalog-adjacent items only when
			// the request is broad; otherwise zero-signal items are noise.
			continue
		}
		rows = append(rows, scored{it: it, score: s})
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].score != rows[j].score {
			return rows[i].score > rows[j].score
		}
		if rows[i].it.Rank != rows[j].it.Rank {
			return rows[i].it.Rank > rows[j].it.Rank
		}
		return rows[i].it.ID < rows[j].it.ID
	})
	if len(rows) > limit {
		rows = rows[:limit]
	}
	out := make([]RecallItem, 0, len(rows))
	for _, r := range rows {
		r.it.Score = r.score
		out = append(out, r.it)
	}
	return out
}

func ruleScore(it RecallItem, taskType string, queryTerms, scopes, entities, projects []string) int {
	s := it.Rank
	if it.Verified {
		s += 20
	}
	if it.Triggers != nil {
		if taskType != "" && containsString(normalizeList(it.Triggers.TaskTypes), taskType) {
			s += 60
		}
		if taskType != "" && strings.EqualFold(it.TaskType, taskType) {
			s += 50
		}
		for _, sc := range scopes {
			if scopeMatches(it, sc) {
				s += 55
			}
		}
		for _, ent := range entities {
			if triggerContains(it.Triggers.Entities, ent) || strings.Contains(strings.ToLower(it.Text), ent) {
				s += 35
			}
		}
	}
	for _, p := range projects {
		if triggerContains(it.Triggers.Entities, p) || strings.Contains(strings.ToLower(it.SourceRef), p) {
			s += 25
		}
	}
	// Lexical query overlap (small bounded term set).
	if len(queryTerms) > 0 {
		triggerText := ""
		if it.Triggers != nil {
			triggerText = it.Triggers.Text()
		}
		hay := strings.ToLower(it.Text + " " + triggerText)
		hits := 0
		for _, t := range queryTerms {
			if len(t) >= 2 && strings.Contains(hay, t) {
				hits++
			}
		}
		s += hits * 8
	}
	// Kind base ordering so execution cards surface before generic facts.
	switch NormalizeRecallKind(it.Kind) {
	case RecallKindWorkflowCard:
		s += 12
	case RecallKindToolPitfall:
		s += 10
	case RecallKindStanceTension:
		s += 6
	}
	return s
}

// dedupRecallItems applies lineage equality first, then bigram Jaccard. When a
// duplicate is found the higher-priority kind survives.
func dedupRecallItems(items []RecallItem, tr *RecallTrace) []RecallItem {
	out := make([]RecallItem, 0, len(items))
	lineageSeen := map[string]int{} // lineage -> index in out
	type textSet struct {
		idx int
		set any // norm.BigramSet
	}
	sets := make([]norm.BigramSet, 0, len(items))
	for _, it := range items {
		// Gate 2a: lineage key.
		if lk := strings.TrimSpace(it.LineageKey); lk != "" {
			if prior, ok := lineageSeen[lk]; ok {
				if recallKindPriority(it.Kind) > recallKindPriority(out[prior].Kind) {
					out[prior] = mergeRecallWinner(out[prior], it)
				}
				tr.RejectReasons["dup_lineage"]++
				continue
			}
			lineageSeen[lk] = len(out)
		}
		// Gate 2b: bigram Jaccard against kept items.
		cur := norm.NewBigramSet(it.Text)
		dup := -1
		for j := range out {
			if norm.JaccardSetsAtLeast(cur, sets[j], RecallDedupJaccard) {
				dup = j
				break
			}
		}
		if dup >= 0 {
			if recallKindPriority(it.Kind) > recallKindPriority(out[dup].Kind) {
				out[dup] = mergeRecallWinner(out[dup], it)
			}
			tr.RejectReasons["dup_bigram"]++
			continue
		}
		out = append(out, it)
		sets = append(sets, cur)
	}
	return out
}

func mergeRecallWinner(keep, drop RecallItem) RecallItem {
	if len(drop.Steps) > len(keep.Steps) {
		keep.Steps = drop.Steps
	}
	if keep.ExpandBody == "" {
		keep.ExpandBody = drop.ExpandBody
	}
	if keep.LineageKey == "" {
		keep.LineageKey = drop.LineageKey
	}
	if keep.Triggers == nil {
		keep.Triggers = drop.Triggers
	}
	return keep
}

// recallKindPriority decides which duplicate survives. Execution steps win for
// workflow questions; value forks keep stance; hard redlines live in the
// resident nucleus and are never in this dynamic pool.
func recallKindPriority(k string) int {
	switch NormalizeRecallKind(k) {
	case RecallKindWorkflowCard:
		return 5
	case RecallKindToolPitfall:
		return 4
	case RecallKindStanceTension:
		return 4
	case RecallKindRuleScoped:
		return 3
	case RecallKindEntityFact:
		return 2
	case RecallKindPersonProfile:
		return 2
	}
	return 1
}

func filterInjected(items []RecallItem, req RecallRequest, injected map[string]struct{}, tr *RecallTrace) []RecallItem {
	exclude := map[string]struct{}{}
	for _, id := range req.ExcludeIDs {
		exclude[strings.TrimSpace(id)] = struct{}{}
	}
	out := make([]RecallItem, 0, len(items))
	for _, it := range items {
		if _, ok := exclude[it.ID]; ok {
			tr.RejectReasons["excluded_request"]++
			continue
		}
		if _, ok := injected[it.ID]; ok {
			tr.RejectReasons["repeat_session"]++
			continue
		}
		if it.LineageKey != "" {
			if _, ok := injected["lineage:"+it.LineageKey]; ok {
				tr.RejectReasons["repeat_lineage"]++
				continue
			}
		}
		out = append(out, it)
	}
	return out
}

// arbitrateRecallBudget enforces per-kind quotas and the total byte ceiling.
func arbitrateRecallBudget(items []RecallItem, totalCap int, tensionActive, toolError bool, tr *RecallTrace) []RecallItem {
	if toolError {
		return items // single precise item; per-item cap applied separately
	}
	quotas := map[string]struct {
		maxItems int
		maxBytes int
	}{
		RecallKindWorkflowCard:  {RecallWorkflowMaxItems, RecallWorkflowMaxBytes},
		RecallKindToolPitfall:   {2, RecallToolOpenMaxBytes},
		RecallKindStanceTension: {2, 600},
		RecallKindRuleScoped:    {2, RecallRuleScopedMaxBytes},
		RecallKindEntityFact:    {4, RecallEntityFactMaxBytes},
		RecallKindPersonProfile: {2, RecallPersonMaxBytes},
	}
	if tensionActive {
		quotas[RecallKindWorkflowCard] = struct {
			maxItems int
			maxBytes int
		}{RecallWorkflowTensionMaxItems, RecallWorkflowTensionMaxBytes}
	}

	usedKindBytes := map[string]int{}
	usedKindItems := map[string]int{}
	totalUsed := 0
	out := make([]RecallItem, 0, len(items))
	for _, it := range items {
		k := NormalizeRecallKind(it.Kind)
		q := quotas[k]
		b := renderBytes(it)
		if q.maxItems > 0 && usedKindItems[k] >= q.maxItems {
			tr.RejectReasons["kind_item_quota"]++
			continue
		}
		if q.maxBytes > 0 && usedKindBytes[k]+b > q.maxBytes {
			tr.RejectReasons["kind_byte_quota"]++
			continue
		}
		if totalUsed+b > totalCap {
			tr.RejectReasons["total_byte_cap"]++
			continue
		}
		out = append(out, it)
		usedKindBytes[k] += b
		usedKindItems[k]++
		totalUsed += b
	}
	return out
}

func finalizeRecallBudget(items []RecallItem, cap int, tensionActive bool, toolError bool, tr *RecallTrace) []RecallItem {
	return arbitrateRecallBudget(items, cap, tensionActive, toolError, tr)
}

func capToolErrorItems(items []RecallItem) []RecallItem {
	out := make([]RecallItem, 0, len(items))
	for _, it := range items {
		if b := renderBytes(it); b > RecallToolErrorItemMaxBytes {
			// Compact the antidote text rather than dropping the match.
			it.Text = truncateBytes(it.Text, RecallToolErrorItemMaxBytes-len(it.DoInstead)-8)
		}
		out = append(out, it)
	}
	return out
}

func expandRecallExplicit(req RecallRequest, items []RecallItem, injected map[string]struct{}) []RecallItem {
	byID := map[string]RecallItem{}
	for _, it := range items {
		byID[it.ID] = it
	}
	var out []RecallItem
	for _, id := range req.ItemIDs {
		if it, ok := byID[strings.TrimSpace(id)]; ok {
			if _, seen := injected[it.ID]; seen {
				continue
			}
			if it.ExpandBody != "" {
				it.Text = it.ExpandBody
			}
			out = append(out, it)
		}
	}
	if h := strings.TrimSpace(req.CatalogHandle); h != "" {
		for _, it := range items {
			if strings.EqualFold(it.ID, h) || strings.EqualFold(it.LineageKey, h) {
				if it.ExpandBody != "" {
					it.Text = it.ExpandBody
				}
				out = append(out, it)
			}
		}
	}
	return out
}

// ---- helpers ----

func (t *RecallTriggers) Text() string {
	if t == nil {
		return ""
	}
	parts := append(append([]string{}, t.TaskTypes...), t.ToolScopes...)
	parts = append(parts, t.ErrorSigs...)
	parts = append(parts, t.Entities...)
	parts = append(parts, t.TaskHint)
	return strings.Join(parts, " ")
}

func renderBytes(it RecallItem) int {
	// The compact one-line Text already carries the rendered steps / warning
	// chain for workflow cards, so counting Text plus the separate antidote
	// field is the accurate injected-context size.
	n := len(it.Text)
	if it.Kind == RecallKindToolPitfall && it.DoInstead != "" {
		n += len(it.DoInstead) + 4 // "Do: " prefix allowance
	}
	return n
}

func sumRenderBytes(items []RecallItem) int {
	n := 0
	for _, it := range items {
		n += renderBytes(it)
	}
	return n
}

// RenderRecallItemBytes exports the arbitration byte accounting for session
// budget bookkeeping in the RPC layer.
func RenderRecallItemBytes(it RecallItem) int { return renderBytes(it) }

func recallTraceID(req RecallRequest, tr *RecallTrace) string {
	h := sha256.New()
	h.Write([]byte(req.SessionID))
	h.Write([]byte{0})
	h.Write([]byte(req.Trigger))
	h.Write([]byte{0})
	h.Write([]byte(req.Query))
	h.Write([]byte{0})
	h.Write([]byte(req.ErrorSig))
	h.Write([]byte{0})
	h.Write([]byte(tr.String()))
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func (t RecallTrace) String() string {
	return strings.Join([]string{
		t.Trigger,
		intToStr(t.Candidates), intToStr(t.AfterDedup), intToStr(t.Selected),
	}, "|")
}

func intToStr(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func tokenizeRecallQuery(q string) []string {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return nil
	}
	// ASCII word tokens plus CJK rune bigrams (bounded).
	var terms []string
	var ascii strings.Builder
	flush := func() {
		if ascii.Len() >= 2 {
			terms = append(terms, ascii.String())
		}
		ascii.Reset()
	}
	var cjk []rune
	flushCJK := func() {
		if len(cjk) >= 2 {
			for i := 0; i+1 < len(cjk) && i < 24; i++ {
				terms = append(terms, string(cjk[i:i+2]))
			}
		}
		cjk = nil
	}
	for _, r := range q {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			if len(cjk) > 0 {
				flushCJK()
			}
			ascii.WriteRune(r)
		case r >= 0x4e00 && r <= 0x9fff:
			flush()
			cjk = append(cjk, r)
		default:
			flush()
			flushCJK()
		}
	}
	flush()
	flushCJK()
	if len(terms) > 32 {
		terms = terms[:32]
	}
	return terms
}

func normalizeKindFilter(kinds []string) []string {
	var out []string
	for _, k := range kinds {
		nk := NormalizeRecallKind(k)
		if ValidRecallKind(nk) {
			out = append(out, nk)
		}
	}
	return out
}

func normalizeToolScopes(in []string) []string {
	var out []string
	for _, s := range in {
		if n := normalizeToolScope([]string{s}); n != "" {
			out = append(out, n)
		}
	}
	return out
}

func normalizeToolScope(in []string) string {
	if len(in) == 0 {
		return ""
	}
	s := strings.ToLower(strings.TrimSpace(in[0]))
	s = strings.TrimPrefix(s, "tool:")
	return s
}

func normalizeEntities(in []string) []string {
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, e := range in {
		e = strings.ToLower(strings.TrimSpace(e))
		if e == "" || seen[e] {
			continue
		}
		seen[e] = true
		out = append(out, e)
	}
	return out
}

func normalizeList(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.ToLower(strings.TrimSpace(s))
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func scopeMatches(it RecallItem, scope string) bool {
	if it.Triggers == nil {
		return false
	}
	for _, s := range it.Triggers.ToolScopes {
		ns := strings.ToLower(strings.TrimSpace(s))
		if ns == scope {
			return true
		}
		// Prefix family match: requesting cli:git matches cli:git-submodule etc.
		if strings.HasPrefix(scope, ns) || strings.HasPrefix(ns, scope) {
			return true
		}
	}
	return false
}

func errorSigMatches(it RecallItem, sig string) bool {
	if it.Triggers == nil {
		return false
	}
	want := NormalizeErrorSignature(sig)
	if want == "" {
		return false
	}
	for _, s := range it.Triggers.ErrorSigs {
		got := NormalizeErrorSignature(s)
		if got == want {
			return true
		}
		// Prefix tolerance: a short canonical fingerprint (e.g.
		// "not_a_git_repository") matches a longer stored signature.
		if len(want) >= 8 && (strings.HasPrefix(got, want) || strings.HasPrefix(want, got)) {
			return true
		}
	}
	return false
}

func textContainsSig(it RecallItem, sig string) bool {
	return strings.Contains(strings.ToLower(it.Text), sig) ||
		strings.Contains(strings.ToLower(it.DoInstead), sig)
}

func triggerContains(list []string, want string) bool {
	for _, s := range list {
		if strings.EqualFold(strings.TrimSpace(s), want) {
			return true
		}
	}
	return false
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// isBlacklistedToolScope rejects Persona's own MCP tool protocol/parameter
// errors and bare generic scopes with no tool name.
func isBlacklistedToolScope(scope string) bool {
	s := strings.ToLower(strings.TrimSpace(scope))
	if strings.HasPrefix(s, "mcp:persona") || strings.Contains(s, "mcp:persona") {
		return true
	}
	// Allowed families only: cli / host / shell / runtime.
	for _, fam := range []string{"cli:", "host:", "shell:", "runtime:"} {
		if strings.HasPrefix(s, fam) && len(s) > len(fam) {
			return false
		}
	}
	return true
}

func isBlacklistedItem(it RecallItem) bool {
	if NormalizeRecallKind(it.Kind) != RecallKindToolPitfall {
		return false
	}
	if it.Triggers == nil || len(it.Triggers.ToolScopes) == 0 {
		return true
	}
	for _, s := range it.Triggers.ToolScopes {
		if !isBlacklistedToolScope(s) {
			return false
		}
	}
	return true
}

func truncateBytes(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	b := []byte(s)
	if max > 3 {
		max -= 3
	}
	for max > 0 && b[max]&0xC0 == 0x80 {
		max--
	}
	return string(b[:max]) + "..."
}
