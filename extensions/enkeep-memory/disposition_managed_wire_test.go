package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func dispositionEnvelope(reqID string, roles any, args any) json.RawMessage {
	env := map[string]any{
		"contribution": connectorID,
		"name":         "enkeep_correction_decide",
		"args":         args,
	}
	if reqID != "" {
		env["request_id"] = reqID
	}
	if roles != nil {
		env[callerRolesWireKey] = roles
	}
	b, _ := json.Marshal(env)
	return b
}

func reopenDispositionApp(t *testing.T, dir string) *app {
	t.Helper()
	st, err := store.OpenWithOptions(dir, serveStoreOpenOptions())
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	c := &curate.Curator{
		St:   st,
		Cfg:  curate.Defaults(),
		Loc:  time.UTC,
		Live: &curate.Live{},
		Now:  func() time.Time { return time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC) },
	}
	c.Publish()
	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c
	a.ensureLiveDeltaHooks()
	a.openLedger(dir)
	return a
}

func TestDispositionConnectorRejectsBadRoleAndTargetInDescribeAndDo(t *testing.T) {
	r := dispRule("rule-auth", ledger.StatusActive)
	a, _ := newDispositionApp(t, nil, r)
	validWrite := dispositionArgs{
		LedgerID:  dispositionLedgerID,
		Decisions: []dispositionDecision{{Action: "harden", RuleID: r.ID, ExpectedRevision: dispRev(0)}},
	}
	validUndo := dispositionArgs{LedgerID: dispositionLedgerID, UndoOpID: "rop-000001-synth"}

	// Reject missing, empty, unauthorized, non-array, and spoofed-in-args roles in both describe and do.
	badRoles := []struct {
		name  string
		roles any
		args  any
	}{
		{"missing_role_write", nil, validWrite},
		{"missing_role_undo", nil, validUndo},
		{"empty_roles", []string{}, validWrite},
		{"worker_role", []string{"worker"}, validWrite},
		{"background_role", []string{"background"}, validWrite},
		{"scoped_leader_without_leader", []string{"leader:synth"}, validWrite},
		{"non_array_role", "main", validWrite},
		{"spoofed_role_in_args", nil, map[string]any{
			"ledger_id":        dispositionLedgerID,
			callerRolesWireKey: []string{"main"},
			"decisions":        validWrite.Decisions,
		}},
	}
	for _, tc := range badRoles {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := a.connector(t.Context(), "actions.describe", dispositionEnvelope("", tc.roles, tc.args)); err == nil {
				t.Fatalf("actions.describe accepted %s", tc.name)
			}
			if _, err := a.connector(t.Context(), "actions.do", dispositionEnvelope("req-"+tc.name, tc.roles, tc.args)); err == nil {
				t.Fatalf("actions.do accepted %s", tc.name)
			}
		})
	}

	// Reject missing, empty, whitespace-padded, or wrong ledger_id even with authorized role.
	badTargets := []struct {
		name string
		args dispositionArgs
	}{
		{"missing_ledger_id_write", dispositionArgs{Decisions: validWrite.Decisions}},
		{"missing_ledger_id_undo", dispositionArgs{UndoOpID: "rop-000001-synth"}},
		{"wrong_ledger_id_write", dispositionArgs{LedgerID: "rulebook", Decisions: validWrite.Decisions}},
		{"wrong_ledger_id_undo", dispositionArgs{LedgerID: "other-ledger", UndoOpID: "rop-000001-synth"}},
		{"padded_ledger_id", dispositionArgs{LedgerID: " " + dispositionLedgerID + " ", Decisions: validWrite.Decisions}},
		{"both_undo_and_decisions", dispositionArgs{LedgerID: dispositionLedgerID, UndoOpID: "rop-1", Decisions: validWrite.Decisions}},
	}
	for _, tc := range badTargets {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := a.connector(t.Context(), "actions.describe", dispositionEnvelope("", []string{"leader"}, tc.args)); err == nil {
				t.Fatalf("actions.describe accepted %s", tc.name)
			}
			if _, err := a.connector(t.Context(), "actions.do", dispositionEnvelope("req-"+tc.name, []string{"main"}, tc.args)); err == nil {
				t.Fatalf("actions.do accepted %s", tc.name)
			}
		})
	}
	if a.ledgerSnapshot().Rules[r.ID].Status != ledger.StatusActive {
		t.Fatalf("rejected calls mutated ledger: %+v", a.ledgerSnapshot().Rules[r.ID])
	}
}

func TestDispositionConnectorAuthorizedRolesDedupAcrossRestartAndEvictedUndo(t *testing.T) {
	r := dispRule("rule-wire", ledger.StatusActive)
	e := dispEntry("entry-wire", "2026-12-28")
	a, _ := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, r)
	dir := a.ledgerHolder().Dir()

	writeArgs := dispositionArgs{
		LedgerID: dispositionLedgerID,
		Decisions: []dispositionDecision{
			{Action: "harden", RuleID: r.ID, ExpectedRevision: dispRev(0)},
			{Action: "discard", CorrectionIDs: []string{e.ID}, Reason: "covered"},
		},
	}

	// Both main and leader pass actions.describe.
	for _, roles := range [][]string{{"main"}, {"leader", "leader:synth"}} {
		if _, err := a.connector(t.Context(), "actions.describe", dispositionEnvelope("", roles, writeArgs)); err != nil {
			t.Fatalf("actions.describe failed for roles %v: %v", roles, err)
		}
	}

	// Execute once as leader; verify no message_ref is returned.
	res1, err := a.connector(t.Context(), "actions.do", dispositionEnvelope("req-1", []string{"leader"}, writeArgs))
	if err != nil {
		t.Fatalf("actions.do first: %v", err)
	}
	m1 := res1.(map[string]any)
	if _, hasMsgRef := m1["message_ref"]; hasMsgRef {
		t.Fatalf("actions.do unexpectedly returned message_ref: %v", m1)
	}
	var payload1 map[string]any
	if err := json.Unmarshal([]byte(m1["text"].(string)), &payload1); err != nil {
		t.Fatal(err)
	}
	opID := payload1["op_id"].(string)

	// Re-submit the same batch with a NEW request_id AND through a restarted app instance (empty in-memory doOnce).
	restarted := reopenDispositionApp(t, dir)
	descDup, err := restarted.connector(t.Context(), "actions.describe", dispositionEnvelope("", []string{"main"}, writeArgs))
	if err != nil {
		t.Fatalf("actions.describe duplicate after restart: %v", err)
	}
	if !strings.Contains(descDup.(map[string]any)["summary"].(string), opID) {
		t.Fatalf("duplicate describe summary = %v, want op_id %s", descDup, opID)
	}
	resDup, err := restarted.connector(t.Context(), "actions.do", dispositionEnvelope("req-2-new", []string{"main"}, writeArgs))
	if err != nil {
		t.Fatalf("actions.do duplicate after restart: %v", err)
	}
	var payloadDup map[string]any
	if err := json.Unmarshal([]byte(resDup.(map[string]any)["text"].(string)), &payloadDup); err != nil {
		t.Fatal(err)
	}
	if payloadDup["op_id"] != opID || payloadDup["duplicate"] != true {
		t.Fatalf("duplicate payload = %v, want op_id=%s duplicate=true", payloadDup, opID)
	}

	// Undo via connector as main succeeds and restores ledger.
	undoArgs := dispositionArgs{LedgerID: dispositionLedgerID, UndoOpID: opID}
	if _, err := restarted.connector(t.Context(), "actions.describe", dispositionEnvelope("", []string{"main"}, undoArgs)); err != nil {
		t.Fatalf("actions.describe undo: %v", err)
	}
	if _, err := restarted.connector(t.Context(), "actions.do", dispositionEnvelope("req-undo-1", []string{"main"}, undoArgs)); err != nil {
		t.Fatalf("actions.do undo: %v", err)
	}
	if got := restarted.ledgerSnapshot().Rules[r.ID]; got.Status != ledger.StatusActive {
		t.Fatalf("status after undo = %s, want active", got.Status)
	}

	// Undoing an evicted seq-numbered ID reports outside undo retention window;
	// a future seq reports not found; a non-seq ID reports not found or outside window.
	if err := restarted.ledgerHolder().Update(func(ls *ledger.State) (bool, error) {
		ls.RetirementOpSeq = 50
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	_, err = restarted.connector(t.Context(), "actions.do", dispositionEnvelope("req-undo-evicted", []string{"leader"}, dispositionArgs{
		LedgerID: dispositionLedgerID, UndoOpID: "rop-000001-evicted",
	}))
	if err == nil || !strings.Contains(err.Error(), "outside undo retention window") {
		t.Fatalf("evicted undo error = %v, want outside undo retention window", err)
	}
	_, err = restarted.connector(t.Context(), "actions.do", dispositionEnvelope("req-undo-future", []string{"leader"}, dispositionArgs{
		LedgerID: dispositionLedgerID, UndoOpID: "rop-999999-future",
	}))
	if err == nil || !strings.Contains(err.Error(), "disposition operation not found") || strings.Contains(err.Error(), "outside undo retention window") {
		t.Fatalf("future undo error = %v, want plain not found", err)
	}
	_, err = restarted.connector(t.Context(), "actions.do", dispositionEnvelope("req-undo-nonseq", []string{"leader"}, dispositionArgs{
		LedgerID: dispositionLedgerID, UndoOpID: "custom-non-seq",
	}))
	if err == nil || !strings.Contains(err.Error(), "not found or outside undo retention window") {
		t.Fatalf("non-seq undo error = %v, want not found or outside undo retention window", err)
	}
}
