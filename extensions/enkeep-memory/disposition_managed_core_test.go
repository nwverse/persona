package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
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

func TestDispositionNoRuleBatchReoccursRunsFreshBatch(t *testing.T) {
	cases := []struct {
		name string
		dec  func(id string) dispositionDecision
	}{
		{
			name: "discard_only",
			dec: func(id string) dispositionDecision {
				return dispositionDecision{Action: "discard", CorrectionIDs: []string{id}, Reason: "already handled"}
			},
		},
		{
			name: "route_only",
			dec: func(id string) dispositionDecision {
				return dispositionDecision{
					Action: "route", CorrectionIDs: []string{id},
					Destination: "project", Target: "synth", Landed: "written to synthetic project doc",
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := dispEntry("entry-reoccur", "2026-12-27")
			a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e})
			dec := tc.dec(e.ID)
			raw, _ := json.Marshal(dispositionArgs{LedgerID: dispositionLedgerID, Decisions: []dispositionDecision{dec}})

			first, err := callDecide(a, dec)
			if err != nil {
				t.Fatalf("first submit: %v", err)
			}
			firstOpID := first["op_id"].(string)
			if entry.IsPendingDisposition(st.S.Entries[e.ID]) {
				t.Fatalf("entry still pending after first submit")
			}

			// Immediate retry is a duplicate in both describe and execute.
			descDup, err := a.describe("enkeep_correction_decide", raw, "leader")
			if err != nil || !strings.Contains(descDup, "已生效") || !strings.Contains(descDup, firstOpID) {
				t.Fatalf("describe duplicate = %q, err=%v", descDup, err)
			}
			dup, err := callDecide(a, dec)
			if err != nil || dup["op_id"] != firstOpID || dup["duplicate"] != true {
				t.Fatalf("immediate duplicate = %v, err=%v", dup, err)
			}

			// Entry re-occurs on a newer day and becomes pending again.
			entry.SetFastHot(st.S.Entries[e.ID], "2026-12-28")
			a.c.Publish()
			if !entry.IsPendingDisposition(st.S.Entries[e.ID]) {
				t.Fatalf("entry did not become pending again")
			}

			// Describe must treat the resubmission as a fresh batch, not duplicate or completion.
			descFresh, err := a.describe("enkeep_correction_decide", raw, "leader")
			if err != nil || strings.Contains(descFresh, "已生效") || strings.Contains(descFresh, "补完") {
				t.Fatalf("describe reoccur = %q, err=%v, want fresh preview", descFresh, err)
			}

			// Execute runs a brand new batch and clears pending status.
			second, err := callDecide(a, dec)
			if err != nil {
				t.Fatalf("second submit after reoccur: %v", err)
			}
			secondOpID := second["op_id"].(string)
			if secondOpID == firstOpID || second["duplicate"] == true || second["completed"] == true {
				t.Fatalf("second submit wrongly deduplicated: %v", second)
			}
			got := st.S.Entries[e.ID]
			if entry.IsPendingDisposition(got) {
				t.Fatalf("entry still pending after second submit")
			}
			if d := got.LatestDisposition(); d == nil || d.OpID != secondOpID || d.PendingDay != "2026-12-28" {
				t.Fatalf("latest disposition = %+v, want op=%s day=2026-12-28", d, secondOpID)
			}
			if len(got.Verdicts) != 2 {
				t.Fatalf("verdicts count = %d, want 2", len(got.Verdicts))
			}

			// Retrying after the second batch is now a duplicate of secondOpID.
			third, err := callDecide(a, dec)
			if err != nil || third["op_id"] != secondOpID || third["duplicate"] != true {
				t.Fatalf("third submit = %v, err=%v, want duplicate of %s", third, err, secondOpID)
			}
		})
	}
}

func TestDispositionHalfWriteRepairReloadRetryDuplicateAndUndo(t *testing.T) {
	rule := dispRule("rule-half", ledger.StatusActive)
	rule.Revision = 2
	eAttach := dispEntry("entry-half-attach", "2026-12-28")
	eDiscard := dispEntry("entry-half-discard", "2026-12-27")
	a, _ := newDispositionApp(t, map[string]*entry.Entry{
		eAttach.ID:  eAttach,
		eDiscard.ID: eDiscard,
	}, rule)
	dir := a.ledgerHolder().Dir()
	initialRule := a.ledgerSnapshot().Clone().Rules[rule.ID]

	batch := []dispositionDecision{
		{Action: "harden", RuleID: rule.ID, CorrectionIDs: []string{eAttach.ID}, ExpectedRevision: dispRev(2)},
		{Action: "discard", CorrectionIDs: []string{eDiscard.ID}, Reason: "already handled"},
	}
	raw, _ := json.Marshal(dispositionArgs{LedgerID: dispositionLedgerID, Decisions: batch})

	// Simulate crash after ledger-state.json commit and before state.json save.
	afterDispositionLedgerCommit = func() error { return errors.New("injected crash before registration") }
	defer func() { afterDispositionLedgerCommit = nil }()
	if _, err := callDecide(a, batch...); err == nil {
		t.Fatal("expected injected failure after ledger commit")
	}
	afterDispositionLedgerCommit = nil

	var opID string
	for _, op := range a.ledgerSnapshot().RetirementOps {
		if op.Kind == ledger.DispositionKind {
			opID = op.ID
		}
	}
	if opID == "" {
		t.Fatal("committed disposition op missing from ledger")
	}
	halfWriteLedgerBytes, err := os.ReadFile(filepath.Join(dir, ledger.File))
	if err != nil {
		t.Fatal(err)
	}
	revAfterCommit := a.ledgerSnapshot().Rules[rule.ID].Revision

	// Reload from disk (fresh process state) and verify preview reports completion.
	reloaded := reopenDispositionApp(t, dir)
	if got := reloaded.c.St.S.Entries[eAttach.ID]; got.LedgerRef != "" || len(got.Verdicts) != 0 {
		t.Fatalf("attach entry unexpectedly mutated before repair: ref=%q verdicts=%d", got.LedgerRef, len(got.Verdicts))
	}
	descRepair, err := reloaded.describe("enkeep_correction_decide", raw, "leader")
	if err != nil || !strings.Contains(descRepair, opID) || !strings.Contains(descRepair, "补完") {
		t.Fatalf("describe half-write = %q, err=%v, want completion summary for %s", descRepair, err, opID)
	}

	// Retry completes only the missing registrations without rewriting ledger-state.json.
	repaired, err := callDecide(reloaded, batch...)
	if err != nil {
		t.Fatalf("repair retry failed: %v", err)
	}
	if repaired["op_id"] != opID || repaired["completed"] != true || repaired["duplicate"] == true {
		t.Fatalf("repair response = %v, want op_id=%s completed=true", repaired, opID)
	}
	afterRepairLedgerBytes, err := os.ReadFile(filepath.Join(dir, ledger.File))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(afterRepairLedgerBytes, halfWriteLedgerBytes) {
		t.Fatal("repair retry modified ledger-state.json")
	}
	gotAttach := reloaded.c.St.S.Entries[eAttach.ID]
	if gotAttach.LedgerRef != rule.ID || entry.IsPendingDisposition(gotAttach) || gotAttach.LatestDisposition() == nil || gotAttach.LatestDisposition().OpID != opID {
		t.Fatalf("repaired attach entry = ref:%q pending:%v disp:%+v", gotAttach.LedgerRef, entry.IsPendingDisposition(gotAttach), gotAttach.LatestDisposition())
	}
	gotDiscard := reloaded.c.St.S.Entries[eDiscard.ID]
	if gotDiscard.LedgerRef != "" || entry.IsPendingDisposition(gotDiscard) || gotDiscard.LatestDisposition() == nil || gotDiscard.LatestDisposition().OpID != opID {
		t.Fatalf("repaired discard entry = ref:%q pending:%v disp:%+v", gotDiscard.LedgerRef, entry.IsPendingDisposition(gotDiscard), gotDiscard.LatestDisposition())
	}

	// Retrying once more is now a pure duplicate in both describe and execute.
	descDup, err := reloaded.describe("enkeep_correction_decide", raw, "leader")
	if err != nil || !strings.Contains(descDup, opID) || !strings.Contains(descDup, "已生效") || strings.Contains(descDup, "补完") {
		t.Fatalf("describe post-repair = %q, err=%v", descDup, err)
	}
	dup, err := callDecide(reloaded, batch...)
	if err != nil || dup["op_id"] != opID || dup["duplicate"] != true || dup["completed"] == true {
		t.Fatalf("post-repair duplicate = %v, err=%v", dup, err)
	}
	if len(reloaded.c.St.S.Entries[eAttach.ID].Verdicts) != 1 || len(reloaded.c.St.S.Entries[eDiscard.ID].Verdicts) != 1 {
		t.Fatalf("post-repair duplicate added extra verdicts")
	}

	// Undo after repair restores both ledger and entries back to initial state.
	if err := callUndo(reloaded, opID); err != nil {
		t.Fatalf("undo after repair: %v", err)
	}
	restoredRule := reloaded.ledgerSnapshot().Rules[rule.ID]
	if restoredRule.Revision <= revAfterCommit {
		t.Fatalf("undo revision %d did not advance past %d", restoredRule.Revision, revAfterCommit)
	}
	gotCopy := *restoredRule
	gotCopy.Revision = initialRule.Revision
	if !reflect.DeepEqual(&gotCopy, initialRule) {
		t.Fatalf("restored rule differs from initial:\n got=%+v\nwant=%+v", &gotCopy, initialRule)
	}
	for _, tc := range []struct {
		id  string
		day string
	}{
		{eAttach.ID, "2026-12-28"},
		{eDiscard.ID, "2026-12-27"},
	} {
		e := reloaded.c.St.S.Entries[tc.id]
		if len(e.Verdicts) != 0 || e.LedgerRef != "" || entry.FastHotDay(e) != tc.day || !entry.IsPendingDisposition(e) {
			t.Fatalf("entry %s after undo = verdicts:%d ref:%q day:%q pending:%v", tc.id, len(e.Verdicts), e.LedgerRef, entry.FastHotDay(e), entry.IsPendingDisposition(e))
		}
	}
}

func TestDispositionHalfWriteUndoBeforeRepairAndMixedPending(t *testing.T) {
	// 1. Undo before repair still works on a half-written batch carrying corrections.
	rule := dispRule("rule-half-undo", ledger.StatusActive)
	e := dispEntry("entry-half-undo", "2026-12-28")
	a, _ := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, rule)
	dir := a.ledgerHolder().Dir()
	batch := []dispositionDecision{
		{Action: "harden", RuleID: rule.ID, CorrectionIDs: []string{e.ID}, ExpectedRevision: dispRev(0)},
	}
	afterDispositionLedgerCommit = func() error { return errors.New("injected stop") }
	defer func() { afterDispositionLedgerCommit = nil }()
	if _, err := callDecide(a, batch...); err == nil {
		t.Fatal("expected injected stop")
	}
	afterDispositionLedgerCommit = nil
	reloaded := reopenDispositionApp(t, dir)
	opID := reloaded.ledgerSnapshot().RetirementOps[len(reloaded.ledgerSnapshot().RetirementOps)-1].ID
	if err := callUndo(reloaded, opID); err != nil {
		t.Fatalf("undo before repair failed: %v", err)
	}
	if got := reloaded.ledgerSnapshot().Rules[rule.ID]; got.Status != ledger.StatusActive {
		t.Fatalf("rule status after undo before repair = %s, want active", got.Status)
	}
	if got := reloaded.c.St.S.Entries[e.ID]; got.LedgerRef != "" || len(got.Verdicts) != 0 || entry.FastHotDay(got) != "2026-12-28" {
		t.Fatalf("entry mutated by undo before repair: ref=%q verdicts=%d day=%q", got.LedgerRef, len(got.Verdicts), entry.FastHotDay(got))
	}

	// 2. Mixed state (one missing registration + one registered and re-pending):
	// first retry completes only the missing entry; second retry runs a fresh batch.
	e1 := dispEntry("entry-mix-1", "2026-12-27")
	e2 := dispEntry("entry-mix-2", "2026-12-27")
	a2, st2 := newDispositionApp(t, map[string]*entry.Entry{e1.ID: e1, e2.ID: e2})
	mixDec := dispositionDecision{Action: "discard", CorrectionIDs: []string{e1.ID, e2.ID}, Reason: "mixed case"}
	first, err := callDecide(a2, mixDec)
	if err != nil {
		t.Fatalf("initial mixed submit: %v", err)
	}
	firstOpID := first["op_id"].(string)
	// Simulate partial state: e1 re-occurred on 2026-12-28 while e2 lost its registration.
	entry.SetFastHot(st2.S.Entries[e1.ID], "2026-12-28")
	st2.S.Entries[e2.ID].Verdicts = nil
	entry.SetFastHot(st2.S.Entries[e2.ID], "2026-12-27")
	a2.c.Publish()

	repaired, err := callDecide(a2, mixDec)
	if err != nil || repaired["op_id"] != firstOpID || repaired["completed"] != true {
		t.Fatalf("mixed repair = %v, err=%v", repaired, err)
	}
	if len(st2.S.Entries[e1.ID].Verdicts) != 1 || !entry.IsPendingDisposition(st2.S.Entries[e1.ID]) {
		t.Fatalf("mixed repair touched already-registered e1: verdicts=%d pending=%v", len(st2.S.Entries[e1.ID].Verdicts), entry.IsPendingDisposition(st2.S.Entries[e1.ID]))
	}
	if entry.IsPendingDisposition(st2.S.Entries[e2.ID]) || st2.S.Entries[e2.ID].LatestDisposition().OpID != firstOpID {
		t.Fatalf("mixed repair did not complete e2")
	}

	// Next retry now sees both registered and e1 still pending, so it runs a fresh batch.
	fresh, err := callDecide(a2, mixDec)
	if err != nil || fresh["op_id"] == firstOpID || fresh["duplicate"] == true || fresh["completed"] == true {
		t.Fatalf("post-repair resubmit = %v, err=%v, want fresh batch", fresh, err)
	}
	if entry.IsPendingDisposition(st2.S.Entries[e1.ID]) || entry.IsPendingDisposition(st2.S.Entries[e2.ID]) {
		t.Fatal("entries still pending after fresh batch")
	}
}

func TestDispositionUndrainedEventHandlingNormalWriteVsRepair(t *testing.T) {
	t.Run("normal_write_finishes_when_undrained_event_arrives_after_ledger_commit", func(t *testing.T) {
		rule := dispRule("rule-undrained-normal", ledger.StatusActive)
		e := dispEntry("entry-undrained-normal", "2026-12-28")
		a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, rule)
		lateEntry := e.Clone()
		afterDispositionLedgerCommit = func() error {
			_, _, err := st.LiveDelta().Append(store.LiveDeltaEvent{
				Kind: store.LiveDeltaFastObserve, At: "2026-12-29T12:00:00Z", Day: "2026-12-29",
				RunID: "synth-late-event", Entry: lateEntry, FastHot: true,
			})
			return err
		}
		defer func() { afterDispositionLedgerCommit = nil }()

		out, err := callDecide(a, dispositionDecision{
			Action: "harden", RuleID: rule.ID, CorrectionIDs: []string{e.ID}, ExpectedRevision: dispRev(0),
		})
		if err != nil {
			t.Fatalf("normal write failed after ledger commit due to late undrained event: %v", err)
		}
		opID := out["op_id"].(string)
		got := st.S.Entries[e.ID]
		if got.LedgerRef != rule.ID || entry.IsPendingDisposition(got) || got.LatestDisposition() == nil || got.LatestDisposition().OpID != opID {
			t.Fatalf("normal write did not finish registration: ref=%q pending=%v disp=%+v", got.LedgerRef, entry.IsPendingDisposition(got), got.LatestDisposition())
		}
	})

	t.Run("repair_rejects_undrained_event_without_mutating_ledger_or_entry", func(t *testing.T) {
		rule := dispRule("rule-undrained-repair", ledger.StatusActive)
		e := dispEntry("entry-undrained-repair", "2026-12-28")
		a, _ := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, rule)
		dir := a.ledgerHolder().Dir()
		batch := []dispositionDecision{
			{Action: "harden", RuleID: rule.ID, CorrectionIDs: []string{e.ID}, ExpectedRevision: dispRev(0)},
		}

		afterDispositionLedgerCommit = func() error { return errors.New("injected half-write stop") }
		defer func() { afterDispositionLedgerCommit = nil }()
		if _, err := callDecide(a, batch...); err == nil {
			t.Fatal("expected injected half-write stop")
		}
		afterDispositionLedgerCommit = nil

		reloaded := reopenDispositionApp(t, dir)
		beforeLedgerBytes, err := os.ReadFile(filepath.Join(dir, ledger.File))
		if err != nil {
			t.Fatal(err)
		}
		beforeEntryJSON, _ := json.Marshal(reloaded.c.St.S.Entries[e.ID])

		if _, _, err := reloaded.c.St.LiveDelta().Append(store.LiveDeltaEvent{
			Kind: store.LiveDeltaFastObserve, At: "2026-12-29T12:00:00Z", Day: "2026-12-29",
			RunID: "synth-repair-blocked", Entry: reloaded.c.St.S.Entries[e.ID].Clone(), FastHot: true,
		}); err != nil {
			t.Fatal(err)
		}

		if _, err := callDecide(reloaded, batch...); err == nil || !strings.Contains(err.Error(), "not persisted yet") {
			t.Fatalf("repair with undrained event error = %v, want not persisted yet", err)
		}
		afterLedgerBytes, err := os.ReadFile(filepath.Join(dir, ledger.File))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(afterLedgerBytes, beforeLedgerBytes) {
			t.Fatal("rejected repair mutated ledger-state.json")
		}
		afterEntryJSON, _ := json.Marshal(reloaded.c.St.S.Entries[e.ID])
		if string(afterEntryJSON) != string(beforeEntryJSON) {
			t.Fatalf("rejected repair mutated entry:\n got=%s\nwant=%s", afterEntryJSON, beforeEntryJSON)
		}
	})
}
