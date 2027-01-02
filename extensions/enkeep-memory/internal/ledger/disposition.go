package ledger

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const (
	DispositionKind     = "supervisor_disposition"
	maxDispositionOps   = 200
	maxDispositionBytes = 3_000_000
)

// DispositionRule stores typed whole-rule before/after images.
type DispositionRule struct {
	ID     string      `json:"id"`
	Before *LedgerRule `json:"before,omitempty"`
	After  *LedgerRule `json:"after,omitempty"`
}

// DispositionState is carried by an existing RetirementOperation.
type DispositionState struct {
	BatchHash       string            `json:"batch_hash,omitempty"`
	Rules           []DispositionRule `json:"rules,omitempty"`
	CorrectionIDs   []string          `json:"correction_ids,omitempty"`
	LedgerRefs      map[string]string `json:"ledger_refs,omitempty"`
	LedgerRefWrites map[string]string `json:"ledger_ref_writes,omitempty"`
}

func cloneDispositionRule(r *LedgerRule) *LedgerRule {
	if r == nil {
		return nil
	}
	b, _ := json.Marshal(r)
	var out LedgerRule
	_ = json.Unmarshal(b, &out)
	return &out
}

func cloneDispositionState(in *DispositionState) *DispositionState {
	if in == nil {
		return nil
	}
	out := &DispositionState{BatchHash: in.BatchHash, CorrectionIDs: append([]string(nil), in.CorrectionIDs...)}
	if len(in.LedgerRefs) > 0 {
		out.LedgerRefs = make(map[string]string, len(in.LedgerRefs))
		for id, ref := range in.LedgerRefs {
			out.LedgerRefs[id] = ref
		}
	}
	if len(in.LedgerRefWrites) > 0 {
		out.LedgerRefWrites = make(map[string]string, len(in.LedgerRefWrites))
		for id, ref := range in.LedgerRefWrites {
			out.LedgerRefWrites[id] = ref
		}
	}
	for _, r := range in.Rules {
		out.Rules = append(out.Rules, DispositionRule{ID: r.ID, Before: cloneDispositionRule(r.Before), After: cloneDispositionRule(r.After)})
	}
	return out
}

// DispositionOperation returns a cloned supervisor operation.
func (s *State) DispositionOperation(id string) (RetirementOperation, bool) {
	if idx := s.findRetirementOpIndex(strings.TrimSpace(id)); idx >= 0 && s.RetirementOps[idx].Kind == DispositionKind && s.RetirementOps[idx].Disposition != nil {
		return s.RetirementOps[idx].Clone(), true
	}
	return RetirementOperation{}, false
}

func parseRetirementOpSeq(id string) (uint64, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(id), "rop-")
	num, tail, sep := strings.Cut(rest, "-")
	seq, err := strconv.ParseUint(num, 10, 64)
	return seq, ok && sep && tail != "" && err == nil && seq > 0
}

// DispositionMissingError distinguishes an evicted disposition op from an unknown or non-disposition ID.
func (s *State) DispositionMissingError(id string) error {
	if s != nil && s.findRetirementOpIndex(id) < 0 {
		if seq, ok := parseRetirementOpSeq(id); !ok {
			return fmt.Errorf("disposition operation not found or outside undo retention window")
		} else if seq <= s.RetirementOpSeq {
			return fmt.Errorf("disposition operation evicted: outside undo retention window")
		}
	}
	return fmt.Errorf("disposition operation not found")
}

func (s *State) dispositionAfterMismatch(d *DispositionState) error {
	for _, obj := range d.Rules {
		if cur := s.Rules[obj.ID]; cur == nil {
			return fmt.Errorf("undo blocked: %s is missing", obj.ID)
		} else if fields := dispositionContentDiff(obj.After, cur); len(fields) > 0 {
			return fmt.Errorf("undo blocked: %s changed fields %s", obj.ID, strings.Join(fields, ","))
		}
	}
	return nil
}

// FindActiveDispositionByHash returns the newest non-undone disposition op matching hash whose rules still match its after-images.
func (s *State) FindActiveDispositionByHash(hash string) (RetirementOperation, bool) {
	for i := len(s.RetirementOps) - 1; s != nil && hash != "" && i >= 0; i-- {
		if op := s.RetirementOps[i]; op.Kind == DispositionKind && op.UndoneAt == "" && op.Disposition != nil && op.Disposition.BatchHash == hash && s.dispositionAfterMismatch(op.Disposition) == nil {
			return op.Clone(), true
		}
	}
	return RetirementOperation{}, false
}

// FinishDisposition records changed rules and enforces the 3 MB / 200-batch retention caps.
func (s *State) FinishDisposition(op *RetirementOperation, before *State, correctionIDs []string) error {
	if before == nil {
		before = NewState()
	}
	if op.Disposition == nil {
		op.Disposition = &DispositionState{}
	}
	op.Disposition.Rules, op.Disposition.CorrectionIDs = nil, append([]string(nil), correctionIDs...)
	for id, after := range s.Rules {
		if !reflect.DeepEqual(before.Rules[id], after) {
			op.Disposition.Rules = append(op.Disposition.Rules, DispositionRule{ID: id, Before: cloneDispositionRule(before.Rules[id]), After: cloneDispositionRule(after)})
		}
	}
	sort.Slice(op.Disposition.Rules, func(i, j int) bool { return op.Disposition.Rules[i].ID < op.Disposition.Rules[j].ID })
	op.Kind, op.MarkedBy, op.ID = DispositionKind, ConfirmedBySupervisor, s.nextRetirementOpID(op.ID)
	s.RetirementOps = append(s.RetirementOps, *op)
	dispIdx, dispSize, total := []int(nil), []int(nil), 0
	for i := range s.RetirementOps {
		if s.RetirementOps[i].Kind == DispositionKind {
			b, _ := json.MarshalIndent(s.RetirementOps[i], "    ", "  ")
			dispIdx, dispSize, total = append(dispIdx, i), append(dispSize, len(b)+2), total+len(b)+2
		}
	}
	if sz := dispSize[len(dispSize)-1]; sz > maxDispositionBytes {
		s.RetirementOps = s.RetirementOps[:len(s.RetirementOps)-1]
		return fmt.Errorf("disposition batch exceeds %d-byte limit (%d bytes); split into smaller batches", maxDispositionBytes, sz)
	}
	for drop := 0; len(dispIdx)-drop > maxDispositionOps || total > maxDispositionBytes; drop++ {
		total -= dispSize[drop]
		s.RetirementOps = slices.Delete(s.RetirementOps, dispIdx[drop]-drop, dispIdx[drop]-drop+1)
	}
	return nil
}

func dispositionContent(r *LedgerRule) map[string]any {
	if r == nil {
		return nil
	}
	return map[string]any{
		"text": r.Text, "compact_text": r.CompactText, "status": r.Status,
		"confirmed_by": r.ConfirmedBy, "scope": r.Scope, "merged_into": r.MergedInto,
		"user_edited": r.UserEdited, "executors": r.Executors,
		"supervisor_decided_at": r.SupervisorDecidedAt,
	}
}

func dispositionContentDiff(after, current *LedgerRule) []string {
	a, c := dispositionContent(after), dispositionContent(current)
	var fields []string
	for k, av := range a {
		if !reflect.DeepEqual(av, c[k]) {
			fields = append(fields, k)
		}
	}
	sort.Strings(fields)
	return fields
}

func newSightingIDs(current, after []string) []string {
	old := make(map[string]bool, len(after))
	for _, id := range after {
		old[id] = true
	}
	var out []string
	for _, id := range current {
		if !old[id] {
			out = append(out, id)
		}
	}
	return out
}

type replayEvidence struct {
	entry        *entry.Entry
	ev           *entry.Evidence
	quote        string
	rel          string
	day          string
	storedID     string
	targetRuleID string
}

func parseSightingRef(id string) string {
	base := BaseEntryID(id)
	rest := strings.TrimPrefix(strings.TrimSpace(id), base)
	rest = strings.TrimPrefix(rest, "@")
	if day := parseSightingDay(id); day != "" {
		rest = strings.TrimSuffix(rest, "@"+day)
	}
	return strings.TrimSpace(rest)
}

func resolveReplayEvidence(st *store.State, id, rel string) (replayEvidence, error) {
	if st == nil {
		return replayEvidence{}, fmt.Errorf("store unavailable for replay %s", id)
	}
	e := st.Entries[BaseEntryID(id)]
	if e == nil {
		return replayEvidence{}, fmt.Errorf("backing entry for evidence %s not found", id)
	}
	if id == e.ID {
		return replayEvidence{entry: e, rel: rel}, nil
	}
	ref, day := parseSightingRef(id), parseSightingDay(id)
	ev, quote, matched := SelectObservationEvidence(st, e, ref, day)
	if (ref != "" || day != "") && !matched {
		return replayEvidence{}, fmt.Errorf("backing evidence row for %s at ref %q day %q not found", id, ref, day)
	}
	return replayEvidence{entry: e, ev: &ev, quote: quote, rel: rel, day: day}, nil
}

// RestoredDispositionRef applies the same conditional LedgerRef restoration as
// the correction registration layer. Current values changed outside the batch win.
func RestoredDispositionRef(d *DispositionState, cid, current string) string {
	if d == nil {
		return current
	}
	if written, ok := d.LedgerRefWrites[cid]; ok && current == written {
		if previous, ok := d.LedgerRefs[cid]; ok {
			return previous
		}
	}
	return current
}

func dispositionSet(values []string) map[string]struct{} {
	out := make(map[string]struct{}, len(values))
	for _, value := range values {
		if value != "" {
			out[value] = struct{}{}
		}
	}
	return out
}

func dispositionTouchedRuleSet(d *DispositionState) map[string]struct{} {
	ids := make([]string, 0, len(d.Rules)+len(d.LedgerRefWrites))
	for _, r := range d.Rules {
		ids = append(ids, r.ID)
	}
	for _, target := range d.LedgerRefWrites {
		ids = append(ids, target)
	}
	return dispositionSet(ids)
}

func dispositionSetsIntersect(a, b map[string]struct{}) bool {
	for value := range a {
		if _, ok := b[value]; ok {
			return true
		}
	}
	return false
}

func dispositionsIntersect(a, b *DispositionState) bool {
	return dispositionSetsIntersect(dispositionTouchedRuleSet(a), dispositionTouchedRuleSet(b)) ||
		dispositionSetsIntersect(dispositionSet(a.CorrectionIDs), dispositionSet(b.CorrectionIDs))
}

// UndoDisposition restores whole before-images only after every rule's decided
// content still matches its after-image. Evidence that arrived later is then
// replayed through the normal ledger accounting entry point.
func (s *State) UndoDisposition(id, at string, st *store.State) ([]string, error) {
	idx := s.findRetirementOpIndex(strings.TrimSpace(id))
	if idx < 0 || s.RetirementOps[idx].Kind != DispositionKind || s.RetirementOps[idx].Disposition == nil {
		return nil, s.DispositionMissingError(id)
	}
	op := &s.RetirementOps[idx]
	if op.UndoneAt != "" {
		return nil, nil
	}
	var blockers []string
	for j := len(s.RetirementOps) - 1; j > idx; j-- {
		later := &s.RetirementOps[j]
		if later.Kind != DispositionKind || later.Disposition == nil || later.UndoneAt != "" {
			continue
		}
		if dispositionsIntersect(op.Disposition, later.Disposition) {
			blockers = append(blockers, fmt.Sprintf("%s (%s)", later.ID, later.At))
		}
	}
	if len(blockers) > 0 {
		return nil, fmt.Errorf("undo blocked: undo later batches first: %s", strings.Join(blockers, ", "))
	}
	if err := s.dispositionAfterMismatch(op.Disposition); err != nil {
		return nil, err
	}
	type replay struct {
		items []replayEvidence
	}
	beforeByID := map[string]*LedgerRule{}
	for _, obj := range op.Disposition.Rules {
		if obj.Before != nil {
			beforeByID[obj.ID] = obj.Before
		}
	}
	futureRule := func(id string) *LedgerRule {
		cur := id
		for i := 0; i < 5; i++ {
			var r *LedgerRule
			if before, ok := beforeByID[cur]; ok {
				r = before
			} else {
				r = s.Rules[cur]
			}
			if r == nil {
				return nil
			}
			if r.MergedInto == "" || r.MergedInto == cur {
				return r
			}
			cur = r.MergedInto
		}
		return nil
	}
	var replays []replay
	for _, obj := range op.Disposition.Rules {
		current, after := s.Rules[obj.ID], obj.After
		violations := map[string]bool{}
		for _, id := range newSightingIDs(current.ViolationIDs, after.ViolationIDs) {
			violations[id] = true
		}
		var ids []struct{ id, rel string }
		for _, id := range newSightingIDs(current.EvidenceIDs, after.EvidenceIDs) {
			if !violations[id] {
				ids = append(ids, struct{ id, rel string }{id, RelReinforce})
			}
		}
		for id := range violations {
			ids = append(ids, struct{ id, rel string }{id, RelViolation})
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i].id < ids[j].id })
		for _, id := range newSightingIDs(current.CounterIDs, after.CounterIDs) {
			ids = append(ids, struct{ id, rel string }{id, RelCounter})
		}
		if obj.Before == nil && len(ids) > 0 {
			return nil, fmt.Errorf("undo blocked: new rule %s has later evidence; route or catalog it instead", obj.ID)
		}
		rp := replay{}
		for _, id := range ids {
			item, err := resolveReplayEvidence(st, id.id, id.rel)
			if err != nil {
				return nil, err
			}
			item.targetRuleID = obj.ID
			item.storedID = id.id
			effectiveRef := RestoredDispositionRef(op.Disposition, item.entry.ID, item.entry.LedgerRef)
			if effectiveRef != "" {
				if target := futureRule(effectiveRef); target != nil && target.Status != StatusRetired && target.MergedInto == "" {
					item.targetRuleID = target.ID
				}
			}
			if futureRule(item.targetRuleID) == nil {
				return nil, fmt.Errorf("undo blocked: replay target rule %s is missing", item.targetRuleID)
			}
			rp.items = append(rp.items, item)
		}
		replays = append(replays, rp)
	}
	trial := s.Clone()
	var restored []string
	for _, obj := range op.Disposition.Rules {
		if obj.Before == nil {
			delete(trial.Rules, obj.ID)
		} else {
			restoredRule := cloneDispositionRule(obj.Before)
			if current := s.Rules[obj.ID]; current != nil && current.Revision > restoredRule.Revision {
				restoredRule.Revision = current.Revision
			}
			// Revision is optimistic concurrency metadata, not part of dispositionContent.
			restoredRule.Revision++
			trial.Rules[obj.ID] = restoredRule
		}
		restored = append(restored, obj.ID)
	}
	for _, rp := range replays {
		for _, item := range rp.items {
			if item.ev == nil {
				AccountEntryToRuleWithPolicy(trial, st, item.entry, item.rel, at, DefaultPolicy(), item.targetRuleID)
			} else {
				accountFromEntryWithPolicyOpts(trial, st, item.entry, item.rel, at, DefaultPolicy(), true,
					entryObservationOverride{evidence: item.ev, quote: item.quote, ruleID: item.targetRuleID, day: item.day})
			}
			target := trial.Rules[item.targetRuleID]
			if target == nil {
				return nil, fmt.Errorf("undo blocked: replay target rule %s is missing", item.targetRuleID)
			}
			var ids []string
			switch item.rel {
			case RelViolation:
				ids = target.ViolationIDs
			case RelCounter:
				ids = target.CounterIDs
			default:
				ids = target.EvidenceIDs
			}
			if !slices.Contains(ids, item.storedID) {
				return nil, fmt.Errorf("undo blocked: replay id %s was not reproduced on rule %s", item.storedID, item.targetRuleID)
			}
		}
	}
	trialOp := &trial.RetirementOps[idx]
	trialOp.LedgerUndoneAt = at
	trialOp.UndoneAt = at
	trialOp.UndoResult = &UndoSummary{OperationID: op.ID, UndoneAt: at, RestoredRules: restored}
	*s = *trial
	return restored, nil
}
