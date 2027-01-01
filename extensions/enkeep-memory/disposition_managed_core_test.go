package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
)

func TestDispositionDanglingLedgerRefAllowsCreateAndExistingStillBlocks(t *testing.T) {
	// Dangling LedgerRef pointing to a non-existent rule (even with a stale tombstone for that missing rule ID)
	// must be treated as unset so a new rule can be created without rule_id.
	dangling := dispEntry("entry-dangling", "2026-12-28")
	dangling.LedgerRef = "lr-missing0001"

	existingRule := dispRule("rule-existing", ledger.StatusActive)
	attached := dispEntry("entry-attached", "2026-12-28")
	attached.LedgerRef = existingRule.ID

	retiredRule := dispRule("rule-retired", ledger.StatusRetired)
	attachedRetired := dispEntry("entry-attached-retired", "2026-12-28")
	attachedRetired.LedgerRef = retiredRule.ID

	a, st := newDispositionApp(t, map[string]*entry.Entry{
		dangling.ID:        dangling,
		attached.ID:        attached,
		attachedRetired.ID: attachedRetired,
	}, existingRule, retiredRule)
	if err := a.ledgerHolder().Update(func(ls *ledger.State) (bool, error) {
		ls.AddLineageTombstone(entry.LineageTombstone{LedgerRef: "lr-missing0001", MarkedBy: "user", MarkedAt: "2026-12-20", Reason: "retired"})
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}

	// Existing active rule ref must still be blocked.
	if _, err := callDecide(a, dispositionDecision{
		Action: "harden", CorrectionIDs: []string{attached.ID}, Text: "Synthetic duplicate rule wording",
	}); err == nil || !strings.Contains(err.Error(), "already belongs to rule") {
		t.Fatalf("existing active LedgerRef error = %v, want already belongs to rule", err)
	}
	// Existing retired rule ref must also still be blocked.
	if _, err := callDecide(a, dispositionDecision{
		Action: "harden", CorrectionIDs: []string{attachedRetired.ID}, Text: "Synthetic retired duplicate wording",
	}); err == nil || !strings.Contains(err.Error(), "already belongs to rule") {
		t.Fatalf("existing retired LedgerRef error = %v, want already belongs to rule", err)
	}

	// Dangling ref must succeed, create a new rule, and restore the original ref on undo.
	out, err := callDecide(a, dispositionDecision{
		Action: "harden", CorrectionIDs: []string{dangling.ID}, Text: "Synthetic rule from dangling ref",
	})
	if err != nil {
		t.Fatalf("dangling LedgerRef create failed: %v", err)
	}
	createdID := st.S.Entries[dangling.ID].LedgerRef
	if createdID == "" || createdID == "lr-missing0001" {
		t.Fatalf("dangling entry LedgerRef = %q, want newly created rule ID", createdID)
	}
	created := a.ledgerSnapshot().Rules[createdID]
	if created == nil || created.Status != ledger.StatusHard {
		t.Fatalf("created rule = %+v, want hard rule", created)
	}
	if err := callUndo(a, out["op_id"].(string)); err != nil {
		t.Fatalf("undo dangling-ref create: %v", err)
	}
	if a.ledgerSnapshot().Rules[createdID] != nil {
		t.Fatalf("created rule %s remained after undo", createdID)
	}
	if got := st.S.Entries[dangling.ID].LedgerRef; got != "lr-missing0001" {
		t.Fatalf("restored LedgerRef = %q, want original dangling ref", got)
	}
}

func TestDispositionDemoteUndoVerbatimAndEntryIsolation(t *testing.T) {
	activeRule := dispRule("rule-demote-a", ledger.StatusActive)
	activeRule.Revision = 3
	activeRule.EvidenceIDs = []string{"entry-backing"}
	backing := dispEntry("entry-backing", "2026-12-28")
	backing.LedgerRef = activeRule.ID

	demotedRule := dispRule("rule-already-demoted", ledger.StatusDemoted)
	userEdited := dispRule("rule-user-edited", ledger.StatusActive)
	userEdited.UserEdited = true

	a, st := newDispositionApp(t, map[string]*entry.Entry{backing.ID: backing}, activeRule, demotedRule, userEdited)
	beforeLedger := a.ledgerSnapshot().Clone()
	beforeEntryJSON, _ := json.Marshal(st.S.Entries[backing.ID])

	// Validation rejects missing reason, correction_ids, non-active/hard status, user-edited rule, or stale revision.
	for _, tc := range []struct {
		name string
		dec  dispositionDecision
	}{
		{"missing_reason", dispositionDecision{Action: "demote", RuleID: activeRule.ID, ExpectedRevision: dispRev(3)}},
		{"missing_rule_id", dispositionDecision{Action: "demote", Reason: "no longer valid"}},
		{"with_correction_ids", dispositionDecision{Action: "demote", RuleID: activeRule.ID, CorrectionIDs: []string{backing.ID}, Reason: "bad", ExpectedRevision: dispRev(3)}},
		{"already_demoted", dispositionDecision{Action: "demote", RuleID: demotedRule.ID, Reason: "redundant", ExpectedRevision: dispRev(0)}},
		{"user_edited", dispositionDecision{Action: "demote", RuleID: userEdited.ID, Reason: "cannot touch", ExpectedRevision: dispRev(0)}},
		{"stale_revision", dispositionDecision{Action: "demote", RuleID: activeRule.ID, Reason: "stale", ExpectedRevision: dispRev(2)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := callDecide(a, tc.dec); err == nil {
				t.Fatalf("demote case %s was unexpectedly accepted", tc.name)
			}
		})
	}

	out, err := callDecide(a, dispositionDecision{
		Action: "demote", RuleID: activeRule.ID, Reason: "contradicts stated preference", ExpectedRevision: dispRev(3),
	})
	if err != nil {
		t.Fatalf("demote active rule: %v", err)
	}
	afterDemote := a.ledgerSnapshot().Rules[activeRule.ID]
	if afterDemote.Status != ledger.StatusDemoted {
		t.Fatalf("status after demote = %s, want demoted", afterDemote.Status)
	}
	if ledger.IsUserOrSeedConfirmed(afterDemote) {
		t.Fatalf("demote unexpectedly set IsUserOrSeedConfirmed true: %+v", afterDemote)
	}
	if afterDemote.ConfirmedBy != "" || afterDemote.HardReason != "" || afterDemote.UserEdited {
		t.Fatalf("demote altered confirmation metadata: %+v", afterDemote)
	}
	if len(a.ledgerSnapshot().RejectedLineages) != 0 {
		t.Fatalf("demote wrote tombstones: %+v", a.ledgerSnapshot().RejectedLineages)
	}
	afterEntryJSON, _ := json.Marshal(st.S.Entries[backing.ID])
	if string(afterEntryJSON) != string(beforeEntryJSON) {
		t.Fatalf("demote mutated backing entry:\n got=%s\nwant=%s", afterEntryJSON, beforeEntryJSON)
	}

	// Undo restores the ledger rule verbatim (only Revision advances monotonically).
	if err := callUndo(a, out["op_id"].(string)); err != nil {
		t.Fatalf("undo demote: %v", err)
	}
	restored := a.ledgerSnapshot().Rules[activeRule.ID]
	if restored.Revision <= afterDemote.Revision {
		t.Fatalf("undo revision %d did not advance past %d", restored.Revision, afterDemote.Revision)
	}
	gotCopy := *restored
	gotCopy.Revision = beforeLedger.Rules[activeRule.ID].Revision
	if !reflect.DeepEqual(&gotCopy, beforeLedger.Rules[activeRule.ID]) {
		t.Fatalf("restored rule differs from before:\n got=%+v\nwant=%+v", &gotCopy, beforeLedger.Rules[activeRule.ID])
	}
	afterUndoEntryJSON, _ := json.Marshal(st.S.Entries[backing.ID])
	if string(afterUndoEntryJSON) != string(beforeEntryJSON) {
		t.Fatalf("undo demote mutated backing entry:\n got=%s\nwant=%s", afterUndoEntryJSON, beforeEntryJSON)
	}
}

func TestDispositionWholeBatchUndoRestoresLedgerVerbatim(t *testing.T) {
	rHarden := dispRule("rule-h", ledger.StatusActive)
	rHarden.Revision = 2
	rDemote := dispRule("rule-d", ledger.StatusActive)
	rDemote.Revision = 1
	rKeep := dispRule("rule-keep", ledger.StatusActive)
	rKeep.Revision = 4
	rDrop := dispRule("rule-drop", ledger.StatusActive)
	rDrop.Revision = 1
	eCreate := dispEntry("entry-create", "2026-12-28")
	eDiscard := dispEntry("entry-discard", "2026-12-27")

	a, st := newDispositionApp(t, map[string]*entry.Entry{
		eCreate.ID: eCreate, eDiscard.ID: eDiscard,
	}, rHarden, rDemote, rKeep, rDrop)
	beforeRules := a.ledgerSnapshot().Clone().Rules

	out, err := callDecide(a,
		dispositionDecision{Action: "harden", RuleID: rHarden.ID, ExpectedRevision: dispRev(2)},
		dispositionDecision{Action: "demote", RuleID: rDemote.ID, Reason: "superseded template", ExpectedRevision: dispRev(1)},
		dispositionDecision{Action: "merge", KeepID: rKeep.ID, DropIDs: []string{rDrop.ID}, Text: "Merged wording",
			ExpectedRevisions: map[string]uint64{rKeep.ID: 4, rDrop.ID: 1}},
		dispositionDecision{Action: "harden", CorrectionIDs: []string{eCreate.ID}, Text: "Newly created synthetic rule"},
		dispositionDecision{Action: "discard", CorrectionIDs: []string{eDiscard.ID}, Reason: "already handled"},
	)
	if err != nil {
		t.Fatalf("mixed batch failed: %v", err)
	}
	if len(a.ledgerSnapshot().Rules) != len(beforeRules)+1 {
		t.Fatalf("rules after batch = %d, want %d", len(a.ledgerSnapshot().Rules), len(beforeRules)+1)
	}
	if err := callUndo(a, out["op_id"].(string)); err != nil {
		t.Fatalf("undo mixed batch: %v", err)
	}
	afterRules := a.ledgerSnapshot().Rules
	if len(afterRules) != len(beforeRules) {
		t.Fatalf("rules after undo = %d, want %d", len(afterRules), len(beforeRules))
	}
	for id, want := range beforeRules {
		got := afterRules[id]
		if got == nil {
			t.Fatalf("rule %s missing after undo", id)
		}
		if got.Revision <= want.Revision {
			t.Fatalf("rule %s revision %d did not advance past %d", id, got.Revision, want.Revision)
		}
		gotCopy := *got
		gotCopy.Revision = want.Revision
		if !reflect.DeepEqual(&gotCopy, want) {
			t.Fatalf("rule %s not restored verbatim:\n got=%+v\nwant=%+v", id, &gotCopy, want)
		}
	}
	for _, cid := range []string{eCreate.ID, eDiscard.ID} {
		e := st.S.Entries[cid]
		if len(e.Verdicts) != 0 || e.LedgerRef != "" {
			t.Fatalf("entry %s not restored: verdicts=%d ref=%q", cid, len(e.Verdicts), e.LedgerRef)
		}
		if entry.FastHotDay(e) == "" {
			t.Fatalf("entry %s lost fast-hot day on undo", cid)
		}
	}
}

func TestDispositionDuplicateBatchIdempotentAndResubmittableAfterUndo(t *testing.T) {
	r := dispRule("rule-dup", ledger.StatusActive)
	e := dispEntry("entry-dup", "2026-12-28")
	a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, r)
	batch := []dispositionDecision{
		{Action: "harden", RuleID: r.ID, ExpectedRevision: dispRev(0)},
		{Action: "discard", CorrectionIDs: []string{e.ID}, Reason: "duplicate test"},
	}

	first, err := callDecide(a, batch...)
	if err != nil {
		t.Fatalf("first submit: %v", err)
	}
	firstOpID := first["op_id"].(string)
	revAfterFirst := a.ledgerSnapshot().Rules[r.ID].Revision
	opsAfterFirst := len(a.ledgerSnapshot().RetirementOps)

	// Re-submitting the exact same batch returns the original op_id without re-applying.
	dup, err := callDecide(a, batch...)
	if err != nil {
		t.Fatalf("duplicate submit failed: %v", err)
	}
	if dup["op_id"] != firstOpID || dup["duplicate"] != true {
		t.Fatalf("duplicate response = %v, want op_id=%s duplicate=true", dup, firstOpID)
	}
	if a.ledgerSnapshot().Rules[r.ID].Revision != revAfterFirst || len(a.ledgerSnapshot().RetirementOps) != opsAfterFirst {
		t.Fatalf("duplicate submit mutated ledger: rev=%d ops=%d", a.ledgerSnapshot().Rules[r.ID].Revision, len(a.ledgerSnapshot().RetirementOps))
	}
	if len(st.S.Entries[e.ID].Verdicts) != 1 {
		t.Fatalf("duplicate submit duplicated entry verdicts: %d", len(st.S.Entries[e.ID].Verdicts))
	}

	// After undo, resubmitting an identical discard batch takes effect again with a fresh op_id.
	if err := callUndo(a, firstOpID); err != nil {
		t.Fatalf("undo first: %v", err)
	}
	discardOnly := []dispositionDecision{{Action: "discard", CorrectionIDs: []string{e.ID}, Reason: "after undo"}}
	second, err := callDecide(a, discardOnly...)
	if err != nil {
		t.Fatalf("submit after undo: %v", err)
	}
	secondOpID := second["op_id"].(string)
	if secondOpID == firstOpID || second["duplicate"] == true {
		t.Fatalf("post-undo submit was wrongly deduplicated: %v", second)
	}
	if err := callUndo(a, secondOpID); err != nil {
		t.Fatalf("undo second: %v", err)
	}
	third, err := callDecide(a, discardOnly...)
	if err != nil {
		t.Fatalf("resubmit same batch after undo: %v", err)
	}
	if third["op_id"] == secondOpID || third["duplicate"] == true {
		t.Fatalf("resubmit after undo returned old op: %v", third)
	}
}

func TestDispositionHardenDemoteRehardenAppliesAndUndoesVerbatim(t *testing.T) {
	for _, viaSystem := range []bool{false, true} {
		name := "supervisor_demote"
		if viaSystem {
			name = "system_demote"
		}
		t.Run(name, func(t *testing.T) {
			r := dispRule("rule-reapply", ledger.StatusActive)
			a, _ := newDispositionApp(t, nil, r)

			// 1. Harden rule A.
			first, err := callDecide(a, dispositionDecision{
				Action: "harden", RuleID: r.ID, ExpectedRevision: dispRev(0),
			})
			if err != nil {
				t.Fatalf("first harden: %v", err)
			}
			firstOpID := first["op_id"].(string)
			revAfterFirst := a.ledgerSnapshot().Rules[r.ID].Revision

			// 2. Demote rule A (either via supervisor batch or direct DemoteRule).
			if viaSystem {
				if err := a.ledgerHolder().Update(func(ls *ledger.State) (bool, error) {
					return ls.DemoteRule(r.ID, "2026-12-29"), nil
				}); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := callDecide(a, dispositionDecision{
					Action: "demote", RuleID: r.ID, Reason: "step down before re-harden",
					ExpectedRevision: dispRev(revAfterFirst),
				}); err != nil {
					t.Fatalf("demote: %v", err)
				}
			}
			afterDemote := a.ledgerSnapshot().Clone().Rules[r.ID]
			if afterDemote.Status != ledger.StatusDemoted {
				t.Fatalf("status after demote = %s, want demoted", afterDemote.Status)
			}

			// Stale retry with the original revision must NOT be treated as duplicate.
			staleRaw, _ := json.Marshal(dispositionArgs{
				LedgerID:  dispositionLedgerID,
				Decisions: []dispositionDecision{{Action: "harden", RuleID: r.ID, ExpectedRevision: dispRev(0)}},
			})
			if _, err := a.describe("enkeep_correction_decide", staleRaw, "leader"); err == nil {
				t.Fatal("describe accepted stale harden after demote as duplicate")
			}
			if _, err := callDecide(a, dispositionDecision{
				Action: "harden", RuleID: r.ID, ExpectedRevision: dispRev(0),
			}); err == nil {
				t.Fatal("stale harden after demote was wrongly treated as duplicate")
			}

			// 3. Re-harden rule A with current revision: describe and execute must both treat it as a fresh write.
			rehardenDec := dispositionDecision{
				Action: "harden", RuleID: r.ID, ExpectedRevision: dispRev(afterDemote.Revision),
			}
			descRaw, _ := json.Marshal(dispositionArgs{
				LedgerID:  dispositionLedgerID,
				Decisions: []dispositionDecision{rehardenDec},
			})
			desc, err := a.describe("enkeep_correction_decide", descRaw, "leader")
			if err != nil {
				t.Fatalf("describe re-harden: %v", err)
			}
			if strings.Contains(desc, "已生效") || !strings.Contains(desc, "定成必须遵守 1") {
				t.Fatalf("describe re-harden = %q, want fresh harden summary", desc)
			}
			third, err := callDecide(a, rehardenDec)
			if err != nil {
				t.Fatalf("third harden: %v", err)
			}
			thirdOpID := third["op_id"].(string)
			if thirdOpID == firstOpID || third["duplicate"] == true {
				t.Fatalf("third harden was wrongly deduplicated: %v", third)
			}
			afterThird := a.ledgerSnapshot().Rules[r.ID]
			if afterThird.Status != ledger.StatusHard || afterThird.Revision <= afterDemote.Revision {
				t.Fatalf("third harden did not take effect: %+v", afterThird)
			}

			// 4. Undo the third batch: rule A returns verbatim to its post-demote state (only Revision advances).
			if err := callUndo(a, thirdOpID); err != nil {
				t.Fatalf("undo third harden: %v", err)
			}
			restored := a.ledgerSnapshot().Rules[r.ID]
			if restored.Revision <= afterThird.Revision {
				t.Fatalf("undo revision %d did not advance past %d", restored.Revision, afterThird.Revision)
			}
			gotCopy := *restored
			gotCopy.Revision = afterDemote.Revision
			if !reflect.DeepEqual(&gotCopy, afterDemote) {
				t.Fatalf("rule after undoing third harden differs from post-demote state:\n got=%+v\nwant=%+v", &gotCopy, afterDemote)
			}
		})
	}
}
