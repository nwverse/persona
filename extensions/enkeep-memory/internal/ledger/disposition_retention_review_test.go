package ledger

import "testing"

func TestDispositionOpsSurviveOrdinaryRetentionAndStayOutOfRecentUndo(t *testing.T) {
	s := NewState()
	s.RetirementOps = append(s.RetirementOps, RetirementOperation{ID: "disp-keep", Kind: DispositionKind})
	for i := 0; i < MaxRetirementOps; i++ {
		s.RetirementOps = append(s.RetirementOps, RetirementOperation{ID: "ordinary", Kind: RetireOpLedgerRule, UndoneAt: "done"})
	}
	s.pruneRetirementOpsExcept("disp-keep", true)
	if _, ok := s.DispositionOperation("disp-keep"); !ok {
		t.Fatal("ordinary retirement pruning removed a disposition operation")
	}
	for i := range s.RetirementOps {
		if s.RetirementOps[i].Kind == RetireOpLedgerRule {
			s.RetirementOps[i].UndoneAt = ""
		}
	}
	for _, op := range s.RecentUndoableRetirementOps(MaxRetirementOps) {
		if op.Kind == DispositionKind {
			t.Fatal("disposition appeared in ordinary recent-undo list")
		}
	}
}
