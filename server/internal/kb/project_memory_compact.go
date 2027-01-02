package kb

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
)

const (
	// defaultProjectMemoryAgentReportedTTL bounds how long unaccepted agent_reported
	// outcome/decision/pitfall rows survive without promotion before compaction prunes them.
	defaultProjectMemoryAgentReportedTTL = 14 * 24 * time.Hour
	// defaultProjectMemoryMaxAgentReported caps live unaccepted agent_reported rows retained
	// per project even inside the TTL window, preventing burst accumulation.
	defaultProjectMemoryMaxAgentReported = 64
	// defaultProjectMemoryAutoCompactBytes triggers in-band atomic compaction once memory.jsonl
	// grows beyond this byte size, leaving small files fast append-only.
	defaultProjectMemoryAutoCompactBytes int64 = 128 << 10
	// defaultProjectMemoryAutoCompactGrowth is the additional byte growth required after an
	// auto-compaction before scanning the file again, preventing rewrite thrashing when all
	// remaining records are live verified entries.
	defaultProjectMemoryAutoCompactGrowth int64 = 64 << 10
)

// Tunable thresholds for tests; production uses the defaults above.
var (
	projectMemoryAgentReportedTTL        = defaultProjectMemoryAgentReportedTTL
	projectMemoryMaxAgentReported        = defaultProjectMemoryMaxAgentReported
	projectMemoryAutoCompactBytes  int64 = defaultProjectMemoryAutoCompactBytes
	projectMemoryAutoCompactGrowth int64 = defaultProjectMemoryAutoCompactGrowth
)

type memoryCompactLine struct {
	rec    ProjectMemoryRecord
	raw    []byte
	parsed bool
}

type projectMemoryCompactPlan struct {
	data    []byte
	removed int
	changed bool
}

// CompactProjectMemory deduplicates identical live pitfall/decision/outcome entries and prunes
// superseded or stale unaccepted agent_reported rows from a project's memory.jsonl, rewriting the
// file atomically (same-directory temp file + fsync + rename) under Store.metaMu and Store.mu.
// Verified (accepted/owner) live decisions, archived accepted outcomes, tombstones, lessons, and
// unknown future record types are preserved without loss. Returns the number of lines removed.
func (e *Engine) CompactProjectMemory(slug string, now time.Time) (int, error) {
	if e == nil || e.Store == nil {
		return 0, nil
	}
	s := e.Store
	if s.readOnly {
		return 0, ErrReadOnly
	}
	if now.IsZero() {
		now = e.now()
	}
	memoryChanged := false
	// Registered before lock defers so observers run after both locks are released.
	defer func() {
		if memoryChanged {
			s.invalidatePrompt()
			s.notify(KindProject, slug, "memory")
		}
	}()
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	target, err := s.projectMemoryWriteTarget(slug, "project memory")
	if err != nil {
		return 0, err
	}
	slug = target
	s.mu.Lock()
	defer s.mu.Unlock()
	removed, newSize, rewritten, err := s.compactProjectMemoryLocked(slug, now)
	if err != nil {
		return 0, err
	}
	e.noteProjectMemoryCompactedLocked(slug, newSize)
	if rewritten {
		memoryChanged = true
	}
	return removed, nil
}

// compactProjectMemories compacts every live writable project's memory.jsonl during periodic Prune.
func (e *Engine) compactProjectMemories(now time.Time) int {
	if e == nil || e.Store == nil || e.Store.ReadOnly() {
		return 0
	}
	if now.IsZero() {
		now = e.now()
	}
	removed := 0
	for _, slug := range e.Store.IDs(KindProject) {
		if slug == "" || SafeID(slug) != slug {
			continue
		}
		p, ok, err := e.Store.ProjectStrict(slug)
		if err != nil || !ok || !p.Live() || p.referenceOnly() {
			continue
		}
		n, err := e.CompactProjectMemory(slug, now)
		if err != nil {
			if !errors.Is(err, ErrReadOnly) && !errors.Is(err, ErrReferenceOnly) && !errors.Is(err, ErrNotFound) {
				e.logf("project %s: compact memory: %v", slug, err)
			}
			continue
		}
		removed += n
	}
	return removed
}

// maybeAutoCompactProjectMemoryLocked runs best-effort atomic compaction after an append once
// memory.jsonl crosses the per-project byte threshold. Callers hold Store.metaMu and Store.mu.
func (e *Engine) maybeAutoCompactProjectMemoryLocked(slug string, now time.Time) {
	if e == nil || e.Store == nil || projectMemoryAutoCompactBytes <= 0 {
		return
	}
	path := e.Store.path(KindProject, slug, "memory.jsonl")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return
	}
	limit := e.memoryCompactAfter[slug]
	if limit <= 0 {
		limit = projectMemoryAutoCompactBytes
	}
	if info.Size() < limit {
		return
	}
	if now.IsZero() {
		now = e.now()
	}
	_, newSize, _, err := e.Store.compactProjectMemoryLocked(slug, now)
	if err != nil {
		e.logf("project %s: auto-compact memory: %v", slug, err)
		return
	}
	e.noteProjectMemoryCompactedLocked(slug, newSize)
}

// noteProjectMemoryCompactedLocked advances the next auto-compaction watermark for slug.
// Callers hold Store.mu.
func (e *Engine) noteProjectMemoryCompactedLocked(slug string, size int64) {
	if e == nil {
		return
	}
	if e.memoryCompactAfter == nil {
		e.memoryCompactAfter = make(map[string]int64)
	}
	next := size + projectMemoryAutoCompactGrowth
	if next < projectMemoryAutoCompactBytes {
		next = projectMemoryAutoCompactBytes
	}
	e.memoryCompactAfter[slug] = next
}

// compactProjectMemoryLocked reads, plans, and atomically replaces projects/<slug>/memory.jsonl
// when deduplication or pruning removes entries or repairs formatting. Callers hold Store.metaMu and Store.mu.
func (s *Store) compactProjectMemoryLocked(slug string, now time.Time) (removed int, newSize int64, rewritten bool, err error) {
	path := s.path(KindProject, slug, "memory.jsonl")
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, 0, false, nil
	}
	if err != nil {
		return 0, 0, false, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return 0, 0, false, fmt.Errorf("project memory path is not a regular file: %s", path)
	}
	if info.Size() == 0 {
		return 0, 0, false, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, false, err
	}
	plan := planProjectMemoryCompaction(raw, now)
	if !plan.changed {
		return 0, info.Size(), false, nil
	}
	if err := archiveWrite(path, plan.data); err != nil {
		return 0, info.Size(), false, err
	}
	return plan.removed, int64(len(plan.data)), true, nil
}

func planProjectMemoryCompaction(raw []byte, now time.Time) projectMemoryCompactPlan {
	if len(raw) == 0 {
		return projectMemoryCompactPlan{}
	}
	body := raw
	if body[len(body)-1] == '\n' {
		body = body[:len(body)-1]
	}

	var (
		items      []memoryCompactLine
		blankLines int
	)
	for _, line := range bytes.Split(body, []byte{'\n'}) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			blankLines++
			continue
		}
		var rec ProjectMemoryRecord
		if json.Unmarshal(trimmed, &rec) == nil && rec.ID != "" {
			items = append(items, memoryCompactLine{rec: rec, raw: line, parsed: true})
		} else {
			// Preserve non-blank lines we cannot parse (e.g. future schema shapes after a
			// rollback or hand-edited fragments) in place and byte-for-byte.
			items = append(items, memoryCompactLine{raw: line, parsed: false})
		}
	}
	if len(items) == 0 {
		if blankLines > 0 {
			return projectMemoryCompactPlan{data: nil, removed: blankLines, changed: true}
		}
		return projectMemoryCompactPlan{}
	}

	// Step 1: Collapse exact duplicate record IDs while keeping chronological order and
	// preserving all unparseable lines in place.
	bestByID := make(map[string]int, len(items))
	for i, item := range items {
		if !item.parsed {
			continue
		}
		prev, ok := bestByID[item.rec.ID]
		if !ok || projectMemoryEntryBetter(item.rec, i, items[prev].rec, prev) {
			bestByID[item.rec.ID] = i
		}
	}
	unique := make([]memoryCompactLine, 0, len(items))
	for i, item := range items {
		if !item.parsed || bestByID[item.rec.ID] == i {
			unique = append(unique, item)
		}
	}

	// Step 2: Index supersession, tombstones, and per-todo latest settlement rounds.
	supersededByNonTombstone := make(map[string]bool)
	retiredByTombstone := make(map[string]bool)
	allSuperseded := make(map[string]bool)
	latestSettlementIdx := make(map[string]int)
	latestSettlementTime := make(map[string]time.Time)
	hasVerifiedPitfall := make(map[string]bool)
	for i, item := range unique {
		if !item.parsed {
			continue
		}
		r := item.rec
		if r.SupersedesID != "" {
			allSuperseded[r.SupersedesID] = true
			switch r.Type {
			case ProjectMemoryRetired:
				retiredByTombstone[r.SupersedesID] = true
			case ProjectMemoryLessonRetired:
				// Lesson tombstones stay scoped to lesson chains.
			default:
				supersededByNonTombstone[r.SupersedesID] = true
			}
		}
		if r.TodoID != "" &&
			r.Verification == ProjectMemoryAccepted &&
			(r.Type == "" || r.Type == ProjectMemoryOutcome) &&
			strings.HasPrefix(r.ID, "accepted:"+r.TodoID+":") {
			latestSettlementIdx[r.TodoID] = i
			if at, ok := projectMemoryRecordTime(r); ok {
				if prev, had := latestSettlementTime[r.TodoID]; !had || at.After(prev) {
					latestSettlementTime[r.TodoID] = at
				}
			}
		}
	}
	for _, item := range unique {
		if !item.parsed {
			continue
		}
		r := item.rec
		if r.Type == ProjectMemoryPitfall && !allSuperseded[r.ID] && !isAgentReportedMemory(r.Verification) {
			if text := strings.ToLower(collapseMemoryLine(r.Conclusion)); text != "" {
				hasVerifiedPitfall[text] = true
			}
		}
	}

	isRetiredRoundSettled := func(r ProjectMemoryRecord, idx int) bool {
		if r.TodoID == "" {
			return true
		}
		settleIdx, ok := latestSettlementIdx[r.TodoID]
		if !ok || settleIdx <= idx {
			return false
		}
		if settleAt, hasSettle := latestSettlementTime[r.TodoID]; hasSettle {
			if recAt, hasRec := projectMemoryRecordTime(r); hasRec && settleAt.Before(recAt) {
				return false
			}
		}
		return true
	}

	// hasUnsettledRetirement reports whether r carries a retirement veto (either on r.ID or on its
	// synthesized legacy inline decision ID) whose settlement round has not yet closed.
	hasUnsettledRetirement := func(r ProjectMemoryRecord, idx int) bool {
		if isRetiredRoundSettled(r, idx) {
			return false
		}
		if retiredByTombstone[r.ID] {
			return true
		}
		return (r.Type == "" || r.Type == ProjectMemoryOutcome) &&
			strings.TrimSpace(r.Decision) != "" &&
			retiredByTombstone[r.ID+legacyDecisionIDSuffix]
	}

	keep := make([]bool, len(unique))
	for i := range keep {
		keep[i] = true
	}

	// Step 3a: Keep only the first memory_retired tombstone per target ID (matching RetireProjectMemoryDetailed).
	seenRetiredTarget := make(map[string]bool)
	for i, item := range unique {
		if !item.parsed {
			continue
		}
		r := item.rec
		if r.Type != ProjectMemoryRetired || r.SupersedesID == "" {
			continue
		}
		if seenRetiredTarget[r.SupersedesID] {
			keep[i] = false
			continue
		}
		seenRetiredTarget[r.SupersedesID] = true
	}

	// Step 3b: Prune superseded or expired unaccepted agent_reported records (outcomes, decisions, pitfalls).
	// Verified (accepted/owner) records, tombstones, lessons, unparseable lines, and unknown future types
	// are never dropped here.
	for i, item := range unique {
		if !keep[i] || !item.parsed {
			continue
		}
		r := item.rec
		if !isCompactableDispatchMemoryType(r.Type) || !isAgentReportedMemory(r.Verification) {
			continue
		}
		if hasUnsettledRetirement(r, i) {
			// Preserve an unsettled retired worker record (including an outcome whose synthesized
			// :legacy-decision was retired) until a matching settlement seal closes this round, so
			// SettleAcceptedProjectMemory enforces S1 resurrection veto even past TTL.
			continue
		}
		hasLiveLegacyDecision := (r.Type == "" || r.Type == ProjectMemoryOutcome) &&
			strings.TrimSpace(r.Decision) != "" &&
			!allSuperseded[r.ID+legacyDecisionIDSuffix]

		if supersededByNonTombstone[r.ID] {
			if !hasLiveLegacyDecision {
				keep[i] = false
			}
			continue
		}
		if retiredByTombstone[r.ID] {
			if !hasLiveLegacyDecision {
				keep[i] = false
			}
			continue
		}
		if isExpiredAgentReportedMemory(r, now) {
			keep[i] = false
		}
	}

	// Step 3c: Deduplicate identical live entries across distinct IDs, keeping highest verification
	// tier (owner > accepted > agent_reported) and newest timestamp/position on ties.
	bestByContent := make(map[string]int)
	for i, item := range unique {
		if !keep[i] || !item.parsed {
			continue
		}
		r := item.rec
		if allSuperseded[r.ID] {
			continue
		}
		if (r.Type == "" || r.Type == ProjectMemoryOutcome) &&
			strings.TrimSpace(r.Decision) != "" &&
			allSuperseded[r.ID+legacyDecisionIDSuffix] {
			continue
		}
		key := projectMemoryContentDedupKey(r, hasVerifiedPitfall)
		if key == "" {
			continue
		}
		if prev, ok := bestByContent[key]; !ok {
			bestByContent[key] = i
		} else if projectMemoryEntryBetter(r, i, unique[prev].rec, prev) {
			keep[prev] = false
			bestByContent[key] = i
		} else {
			keep[i] = false
		}
	}

	// Step 3d: Cap remaining live unaccepted agent_reported records to the newest N entries so bursty
	// unaccepted tasks stay bounded even within the TTL window.
	if projectMemoryMaxAgentReported > 0 {
		var liveAgent []int
		for i, item := range unique {
			if !keep[i] || !item.parsed {
				continue
			}
			r := item.rec
			if !isCompactableDispatchMemoryType(r.Type) || !isAgentReportedMemory(r.Verification) {
				continue
			}
			if retiredByTombstone[r.ID] || hasUnsettledRetirement(r, i) {
				continue
			}
			liveAgent = append(liveAgent, i)
		}
		if len(liveAgent) > projectMemoryMaxAgentReported {
			// Evict non-outcome rows (decisions/pitfalls) before base outcome rows so active
			// worker base outcome IDs remain available for replay suppression as long as possible;
			// within each group, sort oldest-first by timestamp then file index.
			slices.SortStableFunc(liveAgent, func(a, b int) int {
				ra, rb := unique[a].rec, unique[b].rec
				aOut := ra.Type == "" || ra.Type == ProjectMemoryOutcome
				bOut := rb.Type == "" || rb.Type == ProjectMemoryOutcome
				if aOut != bOut {
					if !aOut {
						return -1
					}
					return 1
				}
				ta, okA := projectMemoryRecordTime(ra)
				tb, okB := projectMemoryRecordTime(rb)
				if okA != okB {
					if !okA {
						return -1
					}
					return 1
				}
				if okA && !ta.Equal(tb) {
					if ta.Before(tb) {
						return -1
					}
					return 1
				}
				return a - b
			})
			evict := len(liveAgent) - projectMemoryMaxAgentReported
			for _, idx := range liveAgent[:evict] {
				keep[idx] = false
			}
		}
	}

	kept := 0
	for _, ok := range keep {
		if ok {
			kept++
		}
	}
	removed := (len(items) - kept) + blankLines
	if removed == 0 {
		return projectMemoryCompactPlan{}
	}

	var buf bytes.Buffer
	for i, item := range unique {
		if !keep[i] {
			continue
		}
		buf.Write(item.raw)
		buf.WriteByte('\n')
	}
	return projectMemoryCompactPlan{
		data:    buf.Bytes(),
		removed: removed,
		changed: true,
	}
}

func isCompactableDispatchMemoryType(typ string) bool {
	switch typ {
	case "", ProjectMemoryOutcome, ProjectMemoryDecision, ProjectMemoryPitfall:
		return true
	default:
		return false
	}
}

func isAgentReportedMemory(verification string) bool {
	return verification == "" || verification == ProjectMemoryAgentReported
}

func projectMemoryVerificationRank(verification string) int {
	switch verification {
	case ProjectMemoryOwner:
		return 3
	case ProjectMemoryAccepted:
		return 2
	case "", ProjectMemoryAgentReported:
		return 1
	default:
		// Treat unknown future verification values conservatively as verified.
		return 2
	}
}

func projectMemoryRecordTime(r ProjectMemoryRecord) (time.Time, bool) {
	for _, raw := range []string{r.RecordedAt, r.LastSeenAt} {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if at, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			return at, true
		}
		if at, err := time.Parse(time.RFC3339, raw); err == nil {
			return at, true
		}
	}
	return time.Time{}, false
}

func isExpiredAgentReportedMemory(r ProjectMemoryRecord, now time.Time) bool {
	if now.IsZero() || projectMemoryAgentReportedTTL <= 0 {
		return false
	}
	at, ok := projectMemoryRecordTime(r)
	if !ok {
		return false
	}
	return now.Sub(at) > projectMemoryAgentReportedTTL
}

// projectMemoryEntryBetter reports whether candidate a (at idxA) should replace b (at idxB)
// when deduplicating identical records: higher verification tier wins, then newer valid
// timestamp, then later file position.
func projectMemoryEntryBetter(a ProjectMemoryRecord, idxA int, b ProjectMemoryRecord, idxB int) bool {
	ra, rb := projectMemoryVerificationRank(a.Verification), projectMemoryVerificationRank(b.Verification)
	if ra != rb {
		return ra > rb
	}
	ta, okA := projectMemoryRecordTime(a)
	tb, okB := projectMemoryRecordTime(b)
	if okA && okB && !ta.Equal(tb) {
		return ta.After(tb)
	}
	if okA != okB {
		return okA
	}
	return idxA > idxB
}

func projectMemoryContentDedupKey(r ProjectMemoryRecord, hasVerifiedPitfall map[string]bool) string {
	switch r.Type {
	case ProjectMemoryPitfall:
		text := strings.ToLower(collapseMemoryLine(r.Conclusion))
		if text == "" {
			return ""
		}
		// Deduplicate verified pitfalls globally and drop redundant agent_reported copies once an
		// identical verified pitfall already exists. Otherwise keep agent_reported pitfalls scoped
		// per TodoID so late settlement still finds each todo's unaccepted source row.
		if !isAgentReportedMemory(r.Verification) || hasVerifiedPitfall[text] {
			return "pitfall\x00" + text
		}
		return "pitfall-agent\x00" + r.TodoID + "\x00" + text
	case ProjectMemoryDecision:
		q := strings.ToLower(collapseMemoryLine(r.Question))
		c := strings.ToLower(collapseMemoryLine(r.Decision))
		reason := strings.ToLower(collapseMemoryLine(r.Reason))
		if q == "" && c == "" {
			return ""
		}
		// Keep TodoID in the decision key so per-todo space provenance (spaceanchor) and late
		// settlement promotion by TodoID are never merged across distinct todos.
		return "decision\x00" + r.TodoID + "\x00" + q + "\x00" + c + "\x00" + reason
	default:
		// Live outcomes carry unique replay-suppression IDs (workerPendingProjects) and per-round
		// settlement anchors; superseded or expired agent_reported outcomes are pruned in Step 3b.
		return ""
	}
}
