package main

import (
	"fmt"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestRouteUsesLedgerAttachmentAndDiscardRejectsRule(t *testing.T) {
	r := dispRule("rule-keep", ledger.StatusActive)
	e := dispEntry("entry-a", "2026-12-28")
	a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, r)
	if _, err := callDecide(a, dispositionDecision{Action: "discard", RuleID: r.ID, CorrectionIDs: []string{e.ID}, Reason: "covered"}); err == nil {
		t.Fatal("discard with rule_id was accepted")
	}
	if _, err := callDecide(a, dispositionDecision{Action: "route", RuleID: r.ID, CorrectionIDs: []string{e.ID},
		Destination: "project", Target: "synth", Landed: "synthetic project page written", ExpectedRevision: dispRev(r.Revision)}); err != nil {
		t.Fatal(err)
	}
	if got := st.S.Entries[e.ID].LedgerRef; got != r.ID {
		t.Fatalf("route LedgerRef=%q want %q", got, r.ID)
	}
}

func TestUndoOlderBatchPreservesNewerLedgerRef(t *testing.T) {
	r := dispRule("rule-a", ledger.StatusActive)
	e := dispEntry("entry-a", "2026-12-28")
	a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, r)
	route, err := callDecide(a, dispositionDecision{Action: "route", CorrectionIDs: []string{e.ID},
		Destination: "project", Target: "synth", Landed: "synthetic project page written"})
	if err != nil {
		t.Fatal(err)
	}
	hard, err := callDecide(a, dispositionDecision{Action: "harden", RuleID: r.ID, CorrectionIDs: []string{e.ID}, ExpectedRevision: dispRev(r.Revision)})
	if err != nil {
		t.Fatal(err)
	}
	if err := callUndo(a, route["op_id"].(string)); err != nil {
		t.Fatal(err)
	}
	if got := st.S.Entries[e.ID].LedgerRef; got != r.ID {
		t.Fatalf("undoing route cleared newer harden link: %q", got)
	}
	if err := callUndo(a, hard["op_id"].(string)); err != nil {
		t.Fatal(err)
	}
	if got := st.S.Entries[e.ID].LedgerRef; got != "" {
		t.Fatalf("undoing harden did not restore empty ref: %q", got)
	}
}

func TestUndoCreatedRuleAllowsHardenAgain(t *testing.T) {
	e := dispEntry("entry-a", "2026-12-28")
	a, _ := newDispositionApp(t, map[string]*entry.Entry{e.ID: e})
	first, err := callDecide(a, dispositionDecision{Action: "harden", CorrectionIDs: []string{e.ID}, Text: "Reviewed synthetic wording"})
	if err != nil {
		t.Fatal(err)
	}
	if err := callUndo(a, first["op_id"].(string)); err != nil {
		t.Fatal(err)
	}
	if _, err := callDecide(a, dispositionDecision{Action: "harden", CorrectionIDs: []string{e.ID}, Text: "Reviewed synthetic wording"}); err != nil {
		t.Fatalf("re-harden after undo: %v", err)
	}
	if got := len(a.ledgerSnapshot().Rules); got != 1 {
		t.Fatalf("rules after re-harden=%d", got)
	}
}

type refChainFixture struct {
	app     *app
	st      *store.Store
	entryID string
	ruleIDs []string
	ops     []string
}

func newRefChainFixture(t *testing.T, laterRules int) refChainFixture {
	t.Helper()
	e := dispEntry("entry-a", "2026-12-28")
	var rules []*ledger.LedgerRule
	for i := 0; i < laterRules; i++ {
		rules = append(rules, dispRule(fmt.Sprintf("rule-r%d", i+2), ledger.StatusActive))
	}
	a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, rules...)
	created, err := callDecide(a, dispositionDecision{Action: "harden", CorrectionIDs: []string{e.ID},
		Text: "Synthetic first rule wording"})
	if err != nil {
		t.Fatal(err)
	}
	results := created["results"].([]any)
	firstID := results[0].(map[string]any)["rule_id"].(string)
	f := refChainFixture{app: a, st: st, entryID: e.ID, ruleIDs: []string{firstID}, ops: []string{created["op_id"].(string)}}
	for i, r := range rules {
		out, err := callDecide(a, dispositionDecision{Action: "harden", RuleID: r.ID,
			CorrectionIDs: []string{e.ID}, DropIDs: []string{f.ruleIDs[len(f.ruleIDs)-1]},
			ExpectedRevision: dispRev(r.Revision)})
		if err != nil {
			t.Fatalf("link batch %d: %v", i+2, err)
		}
		f.ruleIDs = append(f.ruleIDs, r.ID)
		f.ops = append(f.ops, out["op_id"].(string))
	}
	return f
}

func (f refChainFixture) ref() string { return f.st.S.Entries[f.entryID].LedgerRef }

func (f refChainFixture) previousRef(opIndex int) string {
	op, _ := f.app.ledgerSnapshot().DispositionOperation(f.ops[opIndex])
	return op.Disposition.LedgerRefs[f.entryID]
}

func (f refChainFixture) assertOriginalAndCanHardenAgain(t *testing.T) {
	t.Helper()
	if got := f.ref(); got != "" {
		t.Fatalf("final LedgerRef=%q, want original empty value", got)
	}
	if _, err := callDecide(f.app, dispositionDecision{Action: "harden", CorrectionIDs: []string{f.entryID},
		Text: "Synthetic replacement wording"}); err != nil {
		t.Fatalf("correction cannot be hardened again: %v", err)
	}
}

func TestDispositionRefChainUndoAFirst(t *testing.T) {
	f := newRefChainFixture(t, 1)
	if err := callUndo(f.app, f.ops[0]); err != nil {
		t.Fatal(err)
	}
	if got := f.ref(); got != f.ruleIDs[1] {
		t.Fatalf("undo A changed current link to %q, want %q", got, f.ruleIDs[1])
	}
	if got := f.previousRef(1); got != "" {
		t.Fatalf("B previous ref=%q after detaching A, want empty", got)
	}
	if err := callUndo(f.app, f.ops[1]); err != nil {
		t.Fatal(err)
	}
	f.assertOriginalAndCanHardenAgain(t)
}

func TestDispositionRefChainUndoBFirst(t *testing.T) {
	f := newRefChainFixture(t, 1)
	if err := callUndo(f.app, f.ops[1]); err != nil {
		t.Fatal(err)
	}
	if got := f.ref(); got != f.ruleIDs[0] {
		t.Fatalf("undo B restored %q, want %q", got, f.ruleIDs[0])
	}
	if err := callUndo(f.app, f.ops[0]); err != nil {
		t.Fatal(err)
	}
	f.assertOriginalAndCanHardenAgain(t)
}

func TestDispositionRefChainUndoMiddleOfThree(t *testing.T) {
	f := newRefChainFixture(t, 2)
	if err := callUndo(f.app, f.ops[1]); err != nil {
		t.Fatal(err)
	}
	if got := f.previousRef(2); got != f.ruleIDs[0] {
		t.Fatalf("C previous ref=%q after detaching B, want %q", got, f.ruleIDs[0])
	}
	if got := f.ref(); got != f.ruleIDs[2] {
		t.Fatalf("undo B changed current link to %q, want %q", got, f.ruleIDs[2])
	}
	if err := callUndo(f.app, f.ops[0]); err != nil {
		t.Fatal(err)
	}
	if got := f.previousRef(2); got != "" {
		t.Fatalf("C previous ref=%q after detaching undone B and A, want empty", got)
	}
	if err := callUndo(f.app, f.ops[2]); err != nil {
		t.Fatal(err)
	}
	f.assertOriginalAndCanHardenAgain(t)
}

func refChainNoopRule(id string) *ledger.LedgerRule {
	r := dispRule(id, ledger.StatusHard)
	r.ConfirmedBy = ledger.ConfirmedBySupervisor
	r.HardReason = ledger.HardSupervisorConfirmed
	return r
}

func decideRefChainHarden(t *testing.T, a *app, r *ledger.LedgerRule, e *entry.Entry, drops ...string) string {
	t.Helper()
	out, err := callDecide(a, dispositionDecision{Action: "harden", RuleID: r.ID,
		CorrectionIDs: []string{e.ID}, DropIDs: drops,
		ExpectedRevision: dispRev(a.ledgerSnapshot().Rules[r.ID].Revision)})
	if err != nil {
		t.Fatal(err)
	}
	return out["op_id"].(string)
}

func TestDispositionRefChainSameRuleTwiceUsesBatchOrder(t *testing.T) {
	r := refChainNoopRule("rule-r1")
	e := dispEntry("entry-a", "2026-12-28")
	a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, r)
	opA := decideRefChainHarden(t, a, r, e)
	opB := decideRefChainHarden(t, a, r, e)
	if err := callUndo(a, opA); err != nil {
		t.Fatal(err)
	}
	if got := st.S.Entries[e.ID].LedgerRef; got != r.ID {
		t.Fatalf("undo A while B remains active changed ref to %q, want %q", got, r.ID)
	}
	op, _ := a.ledgerSnapshot().DispositionOperation(opB)
	if got := op.Disposition.LedgerRefs[e.ID]; got != "" {
		t.Fatalf("B previous ref=%q after detaching A, want empty", got)
	}
	if err := callUndo(a, opB); err != nil {
		t.Fatal(err)
	}
	if got := st.S.Entries[e.ID].LedgerRef; got != "" {
		t.Fatalf("final ref=%q after both undos, want empty", got)
	}
}

func TestDispositionRefChainReturnToSameValueUsesLatestWriter(t *testing.T) {
	r1 := refChainNoopRule("rule-r1")
	r2 := refChainNoopRule("rule-r2")
	e := dispEntry("entry-a", "2026-12-28")
	a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, r1, r2)
	opA := decideRefChainHarden(t, a, r1, e)
	opB := decideRefChainHarden(t, a, r2, e, r1.ID)
	_ = decideRefChainHarden(t, a, r1, e, r2.ID)
	if err := callUndo(a, opA); err != nil {
		t.Fatal(err)
	}
	if got := st.S.Entries[e.ID].LedgerRef; got != r1.ID {
		t.Fatalf("undo A while C is the latest writer restored %q, want %q", got, r1.ID)
	}
	op, _ := a.ledgerSnapshot().DispositionOperation(opB)
	if got := op.Disposition.LedgerRefs[e.ID]; got != "" {
		t.Fatalf("B previous ref=%q after detaching A, want empty", got)
	}
}
