package ledger

import (
	"encoding/json"
	"fmt"
	"reflect"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func dispLedgerRule(id string, status RuleStatus) *LedgerRule {
	return &LedgerRule{ID: id, Kind: KindRule, Scope: "global", Text: "Synthetic rule " + id,
		CompactText: "Synthetic rule " + id, Status: status, Origin: OriginExtracted, Revision: 1}
}

func dispLedgerState(rules ...*LedgerRule) *State {
	s := NewState()
	for _, r := range rules {
		s.Rules[r.ID] = r
	}
	return s
}

func TestDispositionRetentionDeletesOldestNotNewest(t *testing.T) {
	s := dispLedgerState(dispLedgerRule("rule-a", StatusActive))
	first := ""
	last := ""
	for i := 0; i < maxDispositionOps+1; i++ {
		r := s.Rules["rule-a"]
		before := dispLedgerState(cloneDispositionRule(r))
		r.Text = fmt.Sprintf("Synthetic wording version %d", i)
		r.Revision++
		op := RetirementOperation{At: "2026-12-29T00:00:00Z"}
		if err := s.FinishDisposition(&op, before, nil); err != nil {
			t.Fatalf("batch %d: %v", i, err)
		}
		if i == 0 {
			first = op.ID
		}
		if i == maxDispositionOps {
			last = op.ID
		}
	}
	if len(s.RetirementOps) != maxDispositionOps {
		t.Fatalf("operations=%d, want %d", len(s.RetirementOps), maxDispositionOps)
	}
	if _, ok := s.DispositionOperation(first); ok {
		t.Fatal("oldest batch was retained")
	}
	if _, err := s.UndoDisposition(first, "2026-12-29T01:00:00Z", nil); err == nil || !strings.Contains(err.Error(), "outside undo retention window") {
		t.Fatalf("evicted batch undo error = %v, want outside undo retention window", err)
	}
	if _, ok := s.DispositionOperation(last); !ok {
		t.Fatal("newest batch was deleted")
	}
	if _, err := s.UndoDisposition(last, "2026-12-29T01:00:00Z", nil); err != nil {
		t.Fatalf("newest batch should undo: %v", err)
	}
}

func TestSupervisorRewriteKeepsOriginalUserText(t *testing.T) {
	r := dispLedgerRule("rule-a", StatusHard)
	r.ConfirmedBy = "user"
	r.HardReason = HardUserConfirmed
	old := r.Text
	s := dispLedgerState(r)
	if !s.EditRuleText(r.ID, "Supervisor wording", "2026-12-29", ConfirmedBySupervisor) {
		t.Fatal("edit failed")
	}
	if r.UserConfirmedText != old {
		t.Fatalf("user original %q, want %q", r.UserConfirmedText, old)
	}
	if r.UserEdited || r.ConfirmedBy != ConfirmedBySupervisor || r.HardReason != HardSupervisorConfirmed {
		t.Fatalf("supervisor attribution wrong: %+v", r)
	}
}

func TestDispositionHardMergeRequiresNamedOption(t *testing.T) {
	keep := dispLedgerRule("rule-keep", StatusHard)
	drop := dispLedgerRule("rule-drop", StatusHard)
	s := dispLedgerState(keep, drop)
	if err := s.MergeRules(keep.ID, []string{drop.ID}, "merged", "", "", nil, "2026-12-29"); err != nil {
		t.Fatal(err)
	}
	if drop.Status != StatusHard || drop.MergedInto != "" {
		t.Fatal("automatic path merged a hard rule")
	}
	if err := s.MergeRules(keep.ID, []string{drop.ID}, "merged", "", "", nil, "2026-12-29", MergeOptions{Actor: ConfirmedBySupervisor, NamedHard: true}); err != nil {
		t.Fatal(err)
	}
	if drop.Status != StatusRetired || drop.MergedInto != keep.ID || drop.HardReason != "" {
		t.Fatalf("named hard merge result: %+v", drop)
	}
}

func TestRoutedDemotedRuleDoesNotReturnActiveOnDirectEvidence(t *testing.T) {
	r := dispLedgerRule("rule-a", StatusDemoted)
	r.ConfirmedBy = ConfirmedBySupervisor
	r.SupervisorDecidedAt = "2026-12-29T00:00:00Z"
	r.Scope = "project:synth"
	e := &entry.Entry{ID: "entry-a", Facet: entry.Interaction, Type: "correction", Text: "Synthetic direct evidence",
		Origin: entry.SelfReport, LedgerRef: r.ID, Last: "2026-12-29"}
	st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
	s := dispLedgerState(r)
	AccountFromEntryWithPolicy(s, st, e, RelViolation, "2026-12-29", DefaultPolicy())
	if r.Status != StatusDemoted || r.ConfirmedBy != ConfirmedBySupervisor {
		t.Fatalf("routed rule came back: %+v", r)
	}
}

func TestUndoComparesOnlyDecidedContentAndBlocksChangedText(t *testing.T) {
	r := dispLedgerRule("rule-a", StatusActive)
	s := dispLedgerState(r)
	before := s.Clone()
	r.Text = "Supervisor text"
	r.CompactText = "Supervisor text"
	op := RetirementOperation{}
	if err := s.FinishDisposition(&op, before, nil); err != nil {
		t.Fatal(err)
	}
	r.Exception = "later daily exception"
	r.Situation = "later occasion"
	r.ConfirmedAt = "2026-12-30"
	if _, err := s.UndoDisposition(op.ID, "2026-12-30", nil); err != nil {
		t.Fatalf("daily metadata should not block: %v", err)
	}
	if got := s.Rules[r.ID].Text; got != "Synthetic rule rule-a" {
		t.Fatalf("before text not restored: %q", got)
	}

	r2 := dispLedgerRule("rule-b", StatusActive)
	s2 := dispLedgerState(r2)
	before2 := s2.Clone()
	r2.Text = "Supervisor text"
	op2 := RetirementOperation{}
	if err := s2.FinishDisposition(&op2, before2, nil); err != nil {
		t.Fatal(err)
	}
	r2.Text = "Later user wording"
	if _, err := s2.UndoDisposition(op2.ID, "2026-12-30", nil); err == nil || !strings.Contains(err.Error(), "text") {
		t.Fatalf("changed-content undo error = %v", err)
	}
	if r2.Text != "Later user wording" || op2.UndoneAt != "" {
		t.Fatal("blocked undo changed state")
	}
}

func TestUndoNewRuleWithLaterEvidenceRefusesDeletion(t *testing.T) {
	s := dispLedgerState()
	created := dispLedgerRule("rule-new", StatusHard)
	created.EvidenceIDs = []string{"entry-first"}
	s.Rules[created.ID] = created
	op := RetirementOperation{}
	if err := s.FinishDisposition(&op, NewState(), nil); err != nil {
		t.Fatal(err)
	}
	created.EvidenceIDs = append(created.EvidenceIDs, "entry-later")
	_, err := s.UndoDisposition(op.ID, "2026-12-30", nil)
	if err == nil || !strings.Contains(err.Error(), "later evidence") {
		t.Fatalf("new-rule evidence undo error = %v", err)
	}
	if s.Rules[created.ID] == nil {
		t.Fatal("rule with later evidence was deleted")
	}
}

func TestSupervisorHardSurvivesRollbackAndCountsExplicit(t *testing.T) {
	r := dispLedgerRule("rule-a", StatusHard)
	r.ConfirmedBy = ConfirmedBySupervisor
	r.SupervisorDecidedAt = "2026-12-29T00:00:00Z"
	r.HardReason = HardSupervisorConfirmed
	r.PromotionBasis = &PromotionBasis{Method: PromotionMethod2w2sRelaxed}
	s := dispLedgerState(r)
	if !IsUserOrSeedConfirmed(r) || !IsConfirmedHardRule(r) {
		t.Fatal("supervisor is not explicit confirmation")
	}
	s.RollbackV06()
	if r.Status != StatusHard || r.HardReason != HardSupervisorConfirmed {
		t.Fatalf("rollback changed supervisor hard rule: %+v", r)
	}
}

func TestUndoMergeReplaysDirectEvidenceWithProvenance(t *testing.T) {
	keep := dispLedgerRule("rule-keep", StatusActive)
	drop := dispLedgerRule("rule-drop", StatusActive)
	drop.EvidenceIDs = []string{"old-drop-evidence"}
	s := dispLedgerState(keep, drop)
	before := s.Clone()
	if err := s.MergeRules(keep.ID, []string{drop.ID}, "Merged synthetic wording", "", "", nil, "2026-12-29", MergeOptions{Actor: ConfirmedBySupervisor, NamedHard: true}); err != nil {
		t.Fatal(err)
	}
	op := RetirementOperation{}
	if err := s.FinishDisposition(&op, before, nil); err != nil {
		t.Fatal(err)
	}

	e := &entry.Entry{
		ID: "entry-direct", Facet: entry.Interaction, Type: "correction",
		Text: "Label the blue synthetic boxes before noon", Last: "2026-12-29", LedgerRef: keep.ID,
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-direct", Day: "2026-12-29",
			Who: entry.WhoSelf, Role: "user", Speaker: "synthetic",
			SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfCorrection,
			Quote: "Label the blue boxes before noon",
		}},
	}
	st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
	AccountFromEntryWithPolicy(s, st, e, RelViolation, "2026-12-29", DefaultPolicy())
	var after *DispositionRule
	for i := range op.Disposition.Rules {
		if op.Disposition.Rules[i].ID == keep.ID {
			after = &op.Disposition.Rules[i]
		}
	}
	if after == nil {
		t.Fatal("missing keep after-image")
	}
	newIDs := newSightingIDs(s.Rules[keep.ID].ViolationIDs, after.After.ViolationIDs)
	if len(newIDs) == 0 {
		t.Fatal("accounting did not add a violation")
	}

	want := dispLedgerState(cloneDispositionRule(before.Rules[keep.ID]))
	AccountFromEntryWithPolicy(want, st, e, RelViolation, "2026-12-29", DefaultPolicy())
	if _, err := s.UndoDisposition(op.ID, "2026-12-29T12:00:00Z", st); err != nil {
		t.Fatalf("undo replay: %v", err)
	}
	got, expected := s.Rules[keep.ID], want.Rules[keep.ID]
	for _, id := range newIDs {
		var gv, wv *SightingEvent
		for i := range got.ViolationEvents {
			if got.ViolationEvents[i].ID == id {
				gv = &got.ViolationEvents[i]
			}
		}
		for i := range expected.ViolationEvents {
			if expected.ViolationEvents[i].ID == id {
				wv = &expected.ViolationEvents[i]
			}
		}
		if gv == nil || wv == nil || gv.VerifiedDirect != wv.VerifiedDirect {
			t.Fatalf("event provenance got=%+v want=%+v", gv, wv)
		}
	}
	if !reflect.DeepEqual(got.HydratedDays, expected.HydratedDays) ||
		!reflect.DeepEqual(got.HydratedWeeks, expected.HydratedWeeks) ||
		!reflect.DeepEqual(got.HydratedSceneTypes, expected.HydratedSceneTypes) {
		t.Fatalf("hydration mismatch days=%v/%v weeks=%v/%v scenes=%v/%v",
			got.HydratedDays, expected.HydratedDays, got.HydratedWeeks, expected.HydratedWeeks,
			got.HydratedSceneTypes, expected.HydratedSceneTypes)
	}
	if !slices.Contains(got.DistinctScenes, "chats/synth-direct") {
		t.Fatalf("scene lost: %v", got.DistinctScenes)
	}
}

func syntheticRichRule(id, seed string, evCount int) *LedgerRule {
	r := dispLedgerRule(id, StatusActive)
	r.Text = "Synthetic rule wording " + seed
	r.CompactText = r.Text
	for i := 0; i < evCount; i++ {
		eid := fmt.Sprintf("e-%s-%03d", id, i)
		day := fmt.Sprintf("2026-11-%02d", (i%28)+1)
		r.EvidenceIDs = append(r.EvidenceIDs, eid)
		r.ViolationIDs = append(r.ViolationIDs, eid)
		r.ViolationEvents = append(r.ViolationEvents, SightingEvent{ID: eid, Day: day, Quote: "Synthetic quote payload " + seed})
		r.HydratedDays = append(r.HydratedDays, day)
		r.DistinctScenes = append(r.DistinctScenes, fmt.Sprintf("chats/synth-%02d", i%10))
	}
	return r
}

func TestDispositionRetentionByteCapAndOversizedReject(t *testing.T) {
	// 1. Single batch exceeding 3 MB is rejected before modifying RetirementOps.
	big := NewState()
	beforeBig := NewState()
	for i := 0; i < 60; i++ {
		id := fmt.Sprintf("rule-big-%02d", i)
		r := syntheticRichRule(id, strings.Repeat("x", 160), 75)
		beforeBig.Rules[id] = cloneDispositionRule(r)
		r.Text += " updated"
		r.Revision++
		big.Rules[id] = r
	}
	existing := RetirementOperation{ID: "rop-keep-existing", Kind: DispositionKind, At: "2026-12-28T00:00:00Z", Disposition: &DispositionState{}}
	big.RetirementOps = append(big.RetirementOps, existing)
	overOp := RetirementOperation{At: "2026-12-29T00:00:00Z"}
	if err := big.FinishDisposition(&overOp, beforeBig, nil); err == nil || !strings.Contains(err.Error(), "split") {
		t.Fatalf("oversized single batch error = %v, want split hint", err)
	}
	if len(big.RetirementOps) != 1 || big.RetirementOps[0].ID != existing.ID {
		t.Fatalf("oversized reject mutated existing ops: %+v", big.RetirementOps)
	}

	// 2. Repeated medium batches (~700 KB each) evict oldest at the 3 MB boundary well before 200 batches.
	s := NewState()
	for i := 0; i < 12; i++ {
		id := fmt.Sprintf("rule-med-%02d", i)
		s.Rules[id] = syntheticRichRule(id, strings.Repeat("y", 140), 70)
	}
	var ids []string
	for round := 0; round < 7; round++ {
		before := NewState()
		for id, r := range s.Rules {
			before.Rules[id] = cloneDispositionRule(r)
			r.Text = fmt.Sprintf("Synthetic medium round %d %s", round, id)
			r.Revision++
		}
		op := RetirementOperation{At: "2026-12-29T00:00:00Z"}
		if err := s.FinishDisposition(&op, before, nil); err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		ids = append(ids, op.ID)
	}
	if len(s.RetirementOps) >= len(ids) || len(s.RetirementOps) == 0 {
		t.Fatalf("expected byte-cap eviction before 200 batches, kept %d of %d", len(s.RetirementOps), len(ids))
	}
	totalBytes := 0
	for _, op := range s.RetirementOps {
		b, _ := json.MarshalIndent(op, "    ", "  ")
		totalBytes += len(b) + 2
	}
	if totalBytes > maxDispositionBytes {
		t.Fatalf("retained disposition bytes = %d, want <= %d", totalBytes, maxDispositionBytes)
	}
	if _, err := s.UndoDisposition(ids[0], "2026-12-29T01:00:00Z", nil); err == nil || !strings.Contains(err.Error(), "outside undo retention window") {
		t.Fatalf("byte-evicted undo error = %v, want outside undo retention window", err)
	}
	if _, err := s.UndoDisposition(ids[len(ids)-1], "2026-12-29T01:00:00Z", nil); err != nil {
		t.Fatalf("newest retained batch should undo: %v", err)
	}
}

func TestDispositionRetentionIndependentOfMaxRetirementOps(t *testing.T) {
	s := dispLedgerState(dispLedgerRule("rule-iso", StatusActive))
	for i := 0; i < MaxRetirementOps; i++ {
		s.RetirementOps = append(s.RetirementOps, RetirementOperation{
			ID: fmt.Sprintf("ret-%03d", i), Kind: RetireOpLedgerRule, At: "2026-12-28T00:00:00Z",
		})
	}
	for i := 0; i < maxDispositionOps; i++ {
		r := s.Rules["rule-iso"]
		before := dispLedgerState(cloneDispositionRule(r))
		r.Text = fmt.Sprintf("Synthetic iso batch %d", i)
		r.Revision++
		op := RetirementOperation{At: "2026-12-29T00:00:00Z"}
		if err := s.FinishDisposition(&op, before, nil); err != nil {
			t.Fatalf("disp %d: %v", i, err)
		}
	}
	countByKind := func() (ord, disp int) {
		for _, op := range s.RetirementOps {
			if op.Kind == DispositionKind {
				disp++
			} else {
				ord++
			}
		}
		return ord, disp
	}
	if ord, disp := countByKind(); ord != MaxRetirementOps || disp != maxDispositionOps {
		t.Fatalf("after filling both: ord=%d disp=%d, want %d/%d", ord, disp, MaxRetirementOps, maxDispositionOps)
	}
	s.appendRetirementOp(RetirementOperation{ID: "ret-extra", Kind: RetireOpLedgerRule, At: "2026-12-29T01:00:00Z"})
	if ord, disp := countByKind(); ord != MaxRetirementOps || disp != maxDispositionOps {
		t.Fatalf("ordinary append squeezed disposition: ord=%d disp=%d", ord, disp)
	}
	r := s.Rules["rule-iso"]
	before := dispLedgerState(cloneDispositionRule(r))
	r.Text = "Synthetic iso overflow"
	r.Revision++
	op := RetirementOperation{At: "2026-12-29T02:00:00Z"}
	if err := s.FinishDisposition(&op, before, nil); err != nil {
		t.Fatal(err)
	}
	if ord, disp := countByKind(); ord != MaxRetirementOps || disp != maxDispositionOps {
		t.Fatalf("disposition append squeezed ordinary: ord=%d disp=%d", ord, disp)
	}
}

func TestDispositionRetention3MBHeapBudget(t *testing.T) {
	base := NewState()
	for i := 0; i < 5; i++ {
		id := fmt.Sprintf("rule-mem-%02d", i)
		base.Rules[id] = syntheticRichRule(id, strings.Repeat("m", 80), 30)
	}
	baseBytes, err := EncodeState(base)
	if err != nil {
		t.Fatal(err)
	}
	full := base.Clone()
	for round := 0; round < 30; round++ {
		before := NewState()
		for id, r := range full.Rules {
			before.Rules[id] = cloneDispositionRule(r)
			r.Text = fmt.Sprintf("Synthetic mem round %d %s", round, id)
			r.Revision++
		}
		op := RetirementOperation{At: "2026-12-29T00:00:00Z"}
		if err := full.FinishDisposition(&op, before, nil); err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
	}
	fullBytes, err := EncodeState(full)
	if err != nil {
		t.Fatal(err)
	}
	diskDelta := len(fullBytes) - len(baseBytes)
	if diskDelta < 2_700_000 || diskDelta > maxDispositionBytes+20_000 {
		t.Fatalf("unexpected 3MB test disk delta=%d (base=%d full=%d)", diskDelta, len(baseBytes), len(fullBytes))
	}
	base, full = nil, nil
	runtime.GC()
	debug.FreeOSMemory()
	loadedBase, err := ParseState(baseBytes)
	if err != nil {
		t.Fatal(err)
	}
	runtime.GC()
	var mBefore, mAfter runtime.MemStats
	runtime.ReadMemStats(&mBefore)
	loadedFull, err := ParseState(fullBytes)
	if err != nil {
		t.Fatal(err)
	}
	runtime.GC()
	runtime.ReadMemStats(&mAfter)
	runtime.KeepAlive(loadedBase)
	runtime.KeepAlive(loadedFull)
	var heapDelta uint64
	if mAfter.HeapAlloc > mBefore.HeapAlloc {
		heapDelta = mAfter.HeapAlloc - mBefore.HeapAlloc
	}
	t.Logf("3MB retention disk_delta=%d B heap_alloc_delta=%d B (%.2f MiB)", diskDelta, heapDelta, float64(heapDelta)/(1<<20))
	if heapDelta > 5<<20 {
		t.Fatalf("3MB disposition retention heap delta %.2f MiB (%d B) exceeds 5 MiB budget", float64(heapDelta)/(1<<20), heapDelta)
	}
}

func TestDispositionMissingErrorDistinguishesEvictedFutureNonSeqAndOtherOp(t *testing.T) {
	s := dispLedgerState(dispLedgerRule("rule-err", StatusActive))
	// Record an ordinary retirement op that stays in RetirementOps.
	ordOp, ok := s.RetireRuleOperation("rule-err", RetireOpLedgerRule, "2026-12-29", "ordinary retire")
	if !ok {
		t.Fatal("ordinary retire failed")
	}
	// Existing non-disposition op must report plain not found (never evicted).
	if err := s.DispositionMissingError(ordOp.ID); err == nil || err.Error() != "disposition operation not found" {
		t.Fatalf("ordinary op error = %v, want plain not found", err)
	}
	// Record a disposition op with a custom non-seq preferred ID, then evict it past maxDispositionOps.
	r2 := dispLedgerRule("rule-err-2", StatusActive)
	s.Rules[r2.ID] = r2
	firstBefore := dispLedgerState(cloneDispositionRule(r2))
	r2.Text = "Synthetic preferred first"
	r2.Revision++
	customOp := RetirementOperation{ID: "custom-preferred-op", At: "2026-12-29T00:00:00Z"}
	if err := s.FinishDisposition(&customOp, firstBefore, nil); err != nil {
		t.Fatal(err)
	}
	var evictedSeqID string
	for i := 0; i <= maxDispositionOps; i++ {
		before := dispLedgerState(cloneDispositionRule(r2))
		r2.Text = fmt.Sprintf("Synthetic seq round %d", i)
		r2.Revision++
		op := RetirementOperation{At: "2026-12-29T00:00:00Z"}
		if err := s.FinishDisposition(&op, before, nil); err != nil {
			t.Fatalf("round %d: %v", i, err)
		}
		if i == 0 {
			evictedSeqID = op.ID
		}
	}
	if _, err := s.UndoDisposition(evictedSeqID, "2026-12-29T01:00:00Z", nil); err == nil || !strings.Contains(err.Error(), "outside undo retention window") {
		t.Fatalf("evicted seq op error = %v, want evicted outside window", err)
	}
	if _, err := s.UndoDisposition("custom-preferred-op", "2026-12-29T01:00:00Z", nil); err == nil || !strings.Contains(err.Error(), "not found or outside undo retention window") {
		t.Fatalf("evicted non-seq preferred op error = %v, want not found or outside window", err)
	}
	futureID := fmt.Sprintf("rop-%06d-abcdef123456", s.RetirementOpSeq+10)
	if _, err := s.UndoDisposition(futureID, "2026-12-29T01:00:00Z", nil); err == nil || err.Error() != "disposition operation not found" {
		t.Fatalf("future seq op error = %v, want plain not found", err)
	}
}

func TestFindActiveDispositionByHashChecksAfterImages(t *testing.T) {
	r := dispLedgerRule("rule-hash-after", StatusActive)
	s := dispLedgerState(r)
	before := s.Clone()
	r.Status = StatusHard
	r.ConfirmedBy = ConfirmedBySupervisor
	r.SupervisorDecidedAt = "2026-12-29T00:00:00Z"
	r.Revision++
	op := RetirementOperation{At: "2026-12-29T00:00:00Z", Disposition: &DispositionState{BatchHash: "hash-a"}}
	if err := s.FinishDisposition(&op, before, nil); err != nil {
		t.Fatal(err)
	}
	if got, ok := s.FindActiveDispositionByHash("hash-a"); !ok || got.ID != op.ID {
		t.Fatalf("unchanged rule hash lookup got=%q ok=%v, want %q true", got.ID, ok, op.ID)
	}
	// Daily metadata noise must not break duplicate match (same semantics as UndoDisposition).
	r.Exception = "daily exception note"
	if got, ok := s.FindActiveDispositionByHash("hash-a"); !ok || got.ID != op.ID {
		t.Fatalf("non-content metadata broke hash lookup: got=%q ok=%v", got.ID, ok)
	}
	// Once decided content diverges (demoted), the same hash must no longer match as duplicate.
	s.DemoteRule(r.ID, "2026-12-30")
	if got, ok := s.FindActiveDispositionByHash("hash-a"); ok {
		t.Fatalf("demoted rule still matched old hash as duplicate: %q", got.ID)
	}
}
