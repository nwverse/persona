package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func dispositionEnvelope(reqID string, roles any, args any) json.RawMessage {
	return dispositionEnvelopeWithSource(reqID, roles, nil, args)
}

func dispositionEnvelopeWithSource(reqID string, roles any, turnSource any, args any) json.RawMessage {
	return dispositionEnvelopeFull(reqID, roles, turnSource, nil, args)
}

func dispositionEnvelopeFull(reqID string, roles any, turnSource any, grant any, args any) json.RawMessage {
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
	if turnSource != nil {
		env["turn_source"] = turnSource
	}
	if grant != nil {
		env["managed_ledger"] = grant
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
	if m1["op_id"] != opID {
		t.Fatalf("actions.do top-level op_id = %v, want %s", m1["op_id"], opID)
	}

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
	mDup := resDup.(map[string]any)
	if _, hasMsgRef := mDup["message_ref"]; hasMsgRef {
		t.Fatalf("duplicate actions.do unexpectedly returned message_ref: %v", mDup)
	}
	var payloadDup map[string]any
	if err := json.Unmarshal([]byte(mDup["text"].(string)), &payloadDup); err != nil {
		t.Fatal(err)
	}
	if payloadDup["op_id"] != opID || payloadDup["duplicate"] != true || mDup["op_id"] != opID {
		t.Fatalf("duplicate payload = %v (top op_id=%v), want op_id=%s duplicate=true", payloadDup, mDup["op_id"], opID)
	}

	// Undo via connector as main succeeds and restores ledger without message_ref or spurious op_id.
	undoArgs := dispositionArgs{LedgerID: dispositionLedgerID, UndoOpID: opID}
	if _, err := restarted.connector(t.Context(), "actions.describe", dispositionEnvelope("", []string{"main"}, undoArgs)); err != nil {
		t.Fatalf("actions.describe undo: %v", err)
	}
	resUndo, err := restarted.connector(t.Context(), "actions.do", dispositionEnvelope("req-undo-1", []string{"main"}, undoArgs))
	if err != nil {
		t.Fatalf("actions.do undo: %v", err)
	}
	mUndo := resUndo.(map[string]any)
	if _, hasMsgRef := mUndo["message_ref"]; hasMsgRef {
		t.Fatalf("undo unexpectedly returned message_ref: %v", mUndo)
	}
	if _, hasOpID := mUndo["op_id"]; hasOpID {
		t.Fatalf("undo unexpectedly returned top-level op_id: %v", mUndo)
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

func TestDispositionConnectorScheduledForbiddenFieldsAndInteractiveRoute(t *testing.T) {
	r := dispRule("rule-sched", ledger.StatusActive)
	e := dispEntry("entry-sched", "2026-12-28")
	a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, r)

	routeArgs := dispositionArgs{
		LedgerID: dispositionLedgerID,
		Decisions: []dispositionDecision{{
			Action: "route", CorrectionIDs: []string{e.ID},
			Destination: "project", Target: "synth-project", Landed: "recorded in project guide",
		}},
	}

	// Scheduled calls must reject route and any decision carrying destination, landed, or target in both describe and do.
	badScheduled := []struct {
		name       string
		turnSource any
		args       any
	}{
		{"route_full", "scheduled", routeArgs},
		{"discard_with_destination", "scheduled", dispositionArgs{
			LedgerID:  dispositionLedgerID,
			Decisions: []dispositionDecision{{Action: "discard", CorrectionIDs: []string{e.ID}, Reason: "covered", Destination: "space"}},
		}},
		{"discard_with_landed", "scheduled", dispositionArgs{
			LedgerID:  dispositionLedgerID,
			Decisions: []dispositionDecision{{Action: "discard", CorrectionIDs: []string{e.ID}, Reason: "covered", Landed: "saved elsewhere"}},
		}},
		{"discard_with_target", "scheduled", dispositionArgs{
			LedgerID:  dispositionLedgerID,
			Decisions: []dispositionDecision{{Action: "discard", CorrectionIDs: []string{e.ID}, Reason: "covered", Target: "synth-space"}},
		}},
		{"spoofed_turn_source_in_args", "scheduled", map[string]any{
			"ledger_id":   dispositionLedgerID,
			"turn_source": "interactive",
			"decisions":   []dispositionDecision{{Action: "harden", RuleID: r.ID, ExpectedRevision: dispRev(0)}},
		}},
		{"non_string_turn_source", 123, routeArgs},
	}
	for _, tc := range badScheduled {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			if _, err := a.connector(t.Context(), "actions.describe", dispositionEnvelopeWithSource("", []string{"leader"}, tc.turnSource, tc.args)); err == nil {
				t.Fatalf("actions.describe unexpectedly accepted %s", tc.name)
			}
			if _, err := a.connector(t.Context(), "actions.do", dispositionEnvelopeWithSource("req-"+tc.name, []string{"leader"}, tc.turnSource, tc.args)); err == nil {
				t.Fatalf("actions.do unexpectedly accepted %s", tc.name)
			}
		})
	}
	if a.ledgerSnapshot().Rules[r.ID].Status != ledger.StatusActive || !entry.IsPendingDisposition(st.S.Entries[e.ID]) {
		t.Fatalf("rejected scheduled calls mutated state")
	}

	// Scheduled non-routed write and scheduled undo succeed, returning op_id at top-level and in JSON body without message_ref.
	schedWrite := dispositionArgs{
		LedgerID:  dispositionLedgerID,
		Decisions: []dispositionDecision{{Action: "harden", RuleID: r.ID, ExpectedRevision: dispRev(0)}},
	}
	if _, err := a.connector(t.Context(), "actions.describe", dispositionEnvelopeWithSource("", []string{"leader"}, "scheduled", schedWrite)); err != nil {
		t.Fatalf("scheduled describe harden: %v", err)
	}
	resSched, err := a.connector(t.Context(), "actions.do", dispositionEnvelopeWithSource("req-sched-ok", []string{"leader"}, "scheduled", schedWrite))
	if err != nil {
		t.Fatalf("scheduled do harden: %v", err)
	}
	mSched := resSched.(map[string]any)
	if _, hasMsgRef := mSched["message_ref"]; hasMsgRef {
		t.Fatalf("scheduled do returned message_ref: %v", mSched)
	}
	var pSched map[string]any
	if err := json.Unmarshal([]byte(mSched["text"].(string)), &pSched); err != nil {
		t.Fatal(err)
	}
	schedOpID := pSched["op_id"].(string)
	if schedOpID == "" || mSched["op_id"] != schedOpID {
		t.Fatalf("scheduled do op_id mismatch: top=%v body=%v", mSched["op_id"], schedOpID)
	}
	schedUndo := dispositionArgs{LedgerID: dispositionLedgerID, UndoOpID: schedOpID}
	if _, err := a.connector(t.Context(), "actions.describe", dispositionEnvelopeWithSource("", []string{"leader"}, "scheduled", schedUndo)); err != nil {
		t.Fatalf("scheduled describe undo: %v", err)
	}
	if _, err := a.connector(t.Context(), "actions.do", dispositionEnvelopeWithSource("req-sched-undo", []string{"leader"}, "scheduled", schedUndo)); err != nil {
		t.Fatalf("scheduled do undo: %v", err)
	}
	if a.ledgerSnapshot().Rules[r.ID].Status != ledger.StatusActive {
		t.Fatalf("scheduled undo did not restore rule status")
	}

	// Interactive (card-confirmed) calls with omitted or non-scheduled turn_source still allow route with destination/target/landed.
	for _, ts := range []any{nil, "interactive"} {
		if _, err := a.connector(t.Context(), "actions.describe", dispositionEnvelopeWithSource("", []string{"main"}, ts, routeArgs)); err != nil {
			t.Fatalf("interactive describe route (turn_source=%v): %v", ts, err)
		}
	}
	resRoute, err := a.connector(t.Context(), "actions.do", dispositionEnvelopeWithSource("req-interactive-route", []string{"main"}, "interactive", routeArgs))
	if err != nil {
		t.Fatalf("interactive do route: %v", err)
	}
	mRoute := resRoute.(map[string]any)
	if _, hasMsgRef := mRoute["message_ref"]; hasMsgRef {
		t.Fatalf("interactive route returned message_ref: %v", mRoute)
	}
	var pRoute map[string]any
	if err := json.Unmarshal([]byte(mRoute["text"].(string)), &pRoute); err != nil {
		t.Fatal(err)
	}
	routeOpID := pRoute["op_id"].(string)
	if routeOpID == "" || mRoute["op_id"] != routeOpID {
		t.Fatalf("interactive route op_id mismatch: top=%v body=%v", mRoute["op_id"], routeOpID)
	}
	if d := st.S.Entries[e.ID].ResolvedDisposition(); d == nil || d.Action != "route" || d.Destination != "project" || d.Target != "synth-project" || d.Landed != "recorded in project guide" {
		t.Fatalf("interactive route did not persist disposition: %+v", d)
	}

	// Replaying an already-applied route batch under turn_source="scheduled" must still be rejected before dedup.
	if _, err := a.connector(t.Context(), "actions.describe", dispositionEnvelopeWithSource("", []string{"leader"}, "scheduled", routeArgs)); err == nil {
		t.Fatalf("scheduled describe accepted replay of applied route batch")
	}
	if _, err := a.connector(t.Context(), "actions.do", dispositionEnvelopeWithSource("req-sched-replay-route", []string{"leader"}, "scheduled", routeArgs)); err == nil {
		t.Fatalf("scheduled do accepted replay of applied route batch")
	}
}

func TestDispositionConnectorManagedLedgerGrantValidation(t *testing.T) {
	r := dispRule("rule-grant", ledger.StatusActive)
	rOther := dispRule("rule-other", ledger.StatusActive)
	e := dispEntry("entry-grant", "2026-12-28")
	a, st := newDispositionApp(t, map[string]*entry.Entry{e.ID: e}, r, rOther)
	dir := a.ledgerHolder().Dir()

	// Seed a non-disposition retirement op in the same ledger-state.json to verify undo rejects non-disposition ops.
	var nonDispOpID string
	if err := a.ledgerHolder().Update(func(ls *ledger.State) (bool, error) {
		op, ok := ls.RetireRuleOperation(rOther.ID, "ledger_retire", "2026-12-29T11:00:00Z", "manual retire")
		if !ok {
			t.Fatalf("failed to seed non-disposition retire op")
		}
		nonDispOpID = op.ID
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}

	beforeLedger, err := os.ReadFile(filepath.Join(dir, "ledger-state.json"))
	if err != nil {
		t.Fatalf("read initial ledger-state.json: %v", err)
	}
	beforeState, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatalf("read initial state.json: %v", err)
	}

	validWrite1 := dispositionArgs{
		LedgerID:  dispositionLedgerID,
		Decisions: []dispositionDecision{{Action: "harden", RuleID: r.ID, ExpectedRevision: dispRev(0)}},
	}
	validWrite2 := dispositionArgs{
		LedgerID: dispositionLedgerID,
		Decisions: []dispositionDecision{
			{Action: "harden", RuleID: r.ID, ExpectedRevision: dispRev(0)},
			{Action: "discard", CorrectionIDs: []string{e.ID}, Reason: "covered"},
		},
	}
	validUndoArgs := dispositionArgs{LedgerID: dispositionLedgerID, UndoOpID: "rop-000001-synth"}
	mkGrant := func(typ, res, op string, count int) map[string]any {
		return map[string]any{"type": typ, "resource": res, "operation": op, "entry_count": count}
	}

	rejectCases := []struct {
		name       string
		roles      any
		turnSource any
		grant      any
		args       any
	}{
		{"type_empty", []string{"leader"}, "scheduled", mkGrant("", dispositionLedgerID, "write", 1), validWrite1},
		{"type_wrong", []string{"leader"}, "scheduled", mkGrant("remote_revocable", dispositionLedgerID, "write", 1), validWrite1},
		{"type_wrong_case", []string{"leader"}, "scheduled", mkGrant("LOCAL_REVOCABLE", dispositionLedgerID, "write", 1), validWrite1},
		{"resource_empty", []string{"leader"}, "scheduled", mkGrant("local_revocable", "", "write", 1), validWrite1},
		{"resource_mismatch", []string{"leader"}, "scheduled", mkGrant("local_revocable", "other-ledger", "write", 1), validWrite1},
		{"resource_padded", []string{"leader"}, "scheduled", mkGrant("local_revocable", " "+dispositionLedgerID+" ", "write", 1), validWrite1},
		{"resource_and_arg_both_wrong", []string{"leader"}, "scheduled", mkGrant("local_revocable", "other-ledger", "write", 1),
			dispositionArgs{LedgerID: "other-ledger", Decisions: validWrite1.Decisions}},
		{"op_write_with_undo_grant", []string{"leader"}, "scheduled", mkGrant("local_revocable", dispositionLedgerID, "undo", 1), validWrite1},
		{"op_write_with_empty_grant", []string{"leader"}, "scheduled", mkGrant("local_revocable", dispositionLedgerID, "", 1), validWrite1},
		{"op_undo_with_write_grant", []string{"leader"}, "scheduled", mkGrant("local_revocable", dispositionLedgerID, "write", 1), validUndoArgs},
		{"op_undo_with_empty_grant", []string{"leader"}, "scheduled", mkGrant("local_revocable", dispositionLedgerID, "", 1), validUndoArgs},
		{"op_both_decisions_and_undo", []string{"leader"}, "scheduled", mkGrant("local_revocable", dispositionLedgerID, "write", 1),
			dispositionArgs{LedgerID: dispositionLedgerID, UndoOpID: "rop-000001-synth", Decisions: validWrite1.Decisions}},
		{"op_neither_decisions_nor_undo", []string{"leader"}, "scheduled", mkGrant("local_revocable", dispositionLedgerID, "write", 0),
			dispositionArgs{LedgerID: dispositionLedgerID}},
		{"count_too_low_write", []string{"leader"}, "scheduled", mkGrant("local_revocable", dispositionLedgerID, "write", 1), validWrite2},
		{"count_too_high_write", []string{"leader"}, "scheduled", mkGrant("local_revocable", dispositionLedgerID, "write", 2), validWrite1},
		{"count_zero_write", []string{"leader"}, "scheduled", mkGrant("local_revocable", dispositionLedgerID, "write", 0), validWrite1},
		{"count_zero_undo", []string{"leader"}, "scheduled", mkGrant("local_revocable", dispositionLedgerID, "undo", 0), validUndoArgs},
		{"count_two_undo", []string{"leader"}, "scheduled", mkGrant("local_revocable", dispositionLedgerID, "undo", 2), validUndoArgs},
		{"grant_empty_object", []string{"leader"}, "scheduled", map[string]any{}, validWrite1},
		{"grant_non_object", []string{"leader"}, "scheduled", "local_revocable", validWrite1},
		{"grant_string_entry_count", []string{"leader"}, "scheduled",
			map[string]any{"type": "local_revocable", "resource": dispositionLedgerID, "operation": "write", "entry_count": "1"}, validWrite1},
		{"grant_spoofed_in_args_only", []string{"leader"}, nil, nil, map[string]any{
			"ledger_id":      dispositionLedgerID,
			"managed_ledger": mkGrant("local_revocable", dispositionLedgerID, "write", 1),
			"decisions":      validWrite1.Decisions,
		}},
		{"grant_spoofed_in_args_with_bad_outer", []string{"leader"}, "scheduled", mkGrant("local_revocable", dispositionLedgerID, "write", 99), map[string]any{
			"ledger_id":      dispositionLedgerID,
			"managed_ledger": mkGrant("local_revocable", dispositionLedgerID, "write", 1),
			"decisions":      validWrite1.Decisions,
		}},
		{"grant_valid_but_worker_role", []string{"worker"}, "scheduled", mkGrant("local_revocable", dispositionLedgerID, "write", 1), validWrite1},
		{"grant_blocks_route_without_scheduled_turn_source", []string{"main"}, nil, mkGrant("local_revocable", dispositionLedgerID, "write", 1),
			dispositionArgs{LedgerID: dispositionLedgerID, Decisions: []dispositionDecision{{
				Action: "route", CorrectionIDs: []string{e.ID}, Destination: "project", Target: "synth", Landed: "recorded",
			}}}},
		{"grant_blocks_route_with_interactive_turn_source", []string{"main"}, "interactive", mkGrant("local_revocable", dispositionLedgerID, "write", 1),
			dispositionArgs{LedgerID: dispositionLedgerID, Decisions: []dispositionDecision{{
				Action: "route", CorrectionIDs: []string{e.ID}, Destination: "space", Target: "synth", Landed: "recorded",
			}}}},
		{"grant_blocks_route_empty_fields", []string{"main"}, nil, mkGrant("local_revocable", dispositionLedgerID, "write", 1),
			map[string]any{"ledger_id": dispositionLedgerID, "decisions": []map[string]any{{"action": "route", "correction_ids": []string{e.ID}}}}},
		{"grant_blocks_destination_without_scheduled", []string{"main"}, nil, mkGrant("local_revocable", dispositionLedgerID, "write", 1),
			dispositionArgs{LedgerID: dispositionLedgerID, Decisions: []dispositionDecision{{Action: "discard", CorrectionIDs: []string{e.ID}, Reason: "x", Destination: "space"}}}},
		{"grant_blocks_landed_without_scheduled", []string{"main"}, nil, mkGrant("local_revocable", dispositionLedgerID, "write", 1),
			dispositionArgs{LedgerID: dispositionLedgerID, Decisions: []dispositionDecision{{Action: "discard", CorrectionIDs: []string{e.ID}, Reason: "x", Landed: "saved"}}}},
		{"grant_blocks_target_without_scheduled", []string{"main"}, nil, mkGrant("local_revocable", dispositionLedgerID, "write", 1),
			dispositionArgs{LedgerID: dispositionLedgerID, Decisions: []dispositionDecision{{Action: "discard", CorrectionIDs: []string{e.ID}, Reason: "x", Target: "synth"}}}},
		{"grant_blocks_null_destination", []string{"main"}, nil, mkGrant("local_revocable", dispositionLedgerID, "write", 1),
			map[string]any{"ledger_id": dispositionLedgerID, "decisions": []map[string]any{{"action": "harden", "rule_id": r.ID, "expected_revision": 0, "destination": nil}}}},
		{"grant_blocks_null_landed", []string{"main"}, nil, mkGrant("local_revocable", dispositionLedgerID, "write", 1),
			map[string]any{"ledger_id": dispositionLedgerID, "decisions": []map[string]any{{"action": "harden", "rule_id": r.ID, "expected_revision": 0, "landed": nil}}}},
		{"grant_blocks_null_target", []string{"main"}, nil, mkGrant("local_revocable", dispositionLedgerID, "write", 1),
			map[string]any{"ledger_id": dispositionLedgerID, "decisions": []map[string]any{{"action": "harden", "rule_id": r.ID, "expected_revision": 0, "target": nil}}}},
		{"grant_blocks_empty_destination_key", []string{"main"}, nil, mkGrant("local_revocable", dispositionLedgerID, "write", 1),
			map[string]any{"ledger_id": dispositionLedgerID, "decisions": []map[string]any{{"action": "harden", "rule_id": r.ID, "expected_revision": 0, "destination": ""}}}},
		{"grant_blocks_case_variant_destination", []string{"main"}, nil, mkGrant("local_revocable", dispositionLedgerID, "write", 1),
			map[string]any{"ledger_id": dispositionLedgerID, "decisions": []map[string]any{{"action": "harden", "rule_id": r.ID, "expected_revision": 0, "Destination": nil}}}},
		{"undo_rejects_non_disposition_retire_op", []string{"leader"}, "scheduled", mkGrant("local_revocable", dispositionLedgerID, "undo", 1),
			dispositionArgs{LedgerID: dispositionLedgerID, UndoOpID: nonDispOpID}},
		{"undo_rejects_other_ledger_op_id", []string{"leader"}, "scheduled", mkGrant("local_revocable", dispositionLedgerID, "undo", 1),
			dispositionArgs{LedgerID: dispositionLedgerID, UndoOpID: "rulebook-op-0001"}},
	}
	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := a.connector(t.Context(), "actions.do", dispositionEnvelopeFull("req-reject-"+tc.name, tc.roles, tc.turnSource, tc.grant, tc.args)); err == nil {
				t.Fatalf("actions.do unexpectedly accepted %s", tc.name)
			}
		})
	}
	// Scheduled describe must also reject explicit null forbidden field keys via the shared check.
	nullDestArgs := map[string]any{
		"ledger_id": dispositionLedgerID,
		"decisions": []map[string]any{{"action": "harden", "rule_id": r.ID, "expected_revision": 0, "destination": nil}},
	}
	if _, err := a.connector(t.Context(), "actions.describe", dispositionEnvelopeWithSource("", []string{"leader"}, "scheduled", nullDestArgs)); err == nil {
		t.Fatalf("scheduled actions.describe unexpectedly accepted null destination")
	}

	// Verify not a single byte changed on disk across all rejected calls.
	afterLedger, err := os.ReadFile(filepath.Join(dir, "ledger-state.json"))
	if err != nil {
		t.Fatalf("read ledger-state.json after rejects: %v", err)
	}
	afterState, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatalf("read state.json after rejects: %v", err)
	}
	if !bytes.Equal(beforeLedger, afterLedger) {
		t.Fatalf("rejected managed_ledger calls mutated ledger-state.json bytes")
	}
	if !bytes.Equal(beforeState, afterState) {
		t.Fatalf("rejected managed_ledger calls mutated state.json bytes")
	}

	// Matching managed_ledger grant commits multi-entry write, rejects mismatched replay, accepts matching replay, and undoes cleanly.
	writeGrant := mkGrant("local_revocable", dispositionLedgerID, "write", 2)
	resWrite, err := a.connector(t.Context(), "actions.do", dispositionEnvelopeFull("req-grant-write", []string{"leader"}, "scheduled", writeGrant, validWrite2))
	if err != nil {
		t.Fatalf("valid managed_ledger write failed: %v", err)
	}
	mw := resWrite.(map[string]any)
	if _, hasMsgRef := mw["message_ref"]; hasMsgRef {
		t.Fatalf("managed write unexpectedly returned message_ref: %v", mw)
	}
	var pw map[string]any
	if err := json.Unmarshal([]byte(mw["text"].(string)), &pw); err != nil {
		t.Fatal(err)
	}
	opID := pw["op_id"].(string)
	if opID == "" || mw["op_id"] != opID {
		t.Fatalf("managed write op_id mismatch: top=%v body=%v", mw["op_id"], opID)
	}
	if a.ledgerSnapshot().Rules[r.ID].Status != ledger.StatusHard || entry.IsPendingDisposition(st.S.Entries[e.ID]) {
		t.Fatalf("managed write did not apply both decisions")
	}
	// Duplicate replay with wrong entry_count must fail before dedup; matching entry_count returns duplicate=true.
	if _, err := a.connector(t.Context(), "actions.do", dispositionEnvelopeFull("req-grant-dup-bad", []string{"leader"}, "scheduled",
		mkGrant("local_revocable", dispositionLedgerID, "write", 1), validWrite2)); err == nil {
		t.Fatalf("duplicate replay with wrong entry_count unexpectedly succeeded")
	}
	resDup, err := a.connector(t.Context(), "actions.do", dispositionEnvelopeFull("req-grant-dup-ok", []string{"leader"}, "scheduled", writeGrant, validWrite2))
	if err != nil {
		t.Fatalf("duplicate replay with matching grant failed: %v", err)
	}
	if resDup.(map[string]any)["op_id"] != opID {
		t.Fatalf("duplicate replay op_id = %v, want %s", resDup.(map[string]any)["op_id"], opID)
	}
	// Undo of the committed op with wrong resource is rejected; matching undo grant succeeds and restores both stores.
	undoArgs := dispositionArgs{LedgerID: dispositionLedgerID, UndoOpID: opID}
	if _, err := a.connector(t.Context(), "actions.do", dispositionEnvelopeFull("req-grant-undo-bad-res", []string{"leader"}, "scheduled",
		mkGrant("local_revocable", "other-ledger", "undo", 1), undoArgs)); err == nil {
		t.Fatalf("managed undo with wrong resource unexpectedly succeeded")
	}
	resUndo, err := a.connector(t.Context(), "actions.do", dispositionEnvelopeFull("req-grant-undo-ok", []string{"leader"}, "scheduled",
		mkGrant("local_revocable", dispositionLedgerID, "undo", 1), undoArgs))
	if err != nil {
		t.Fatalf("valid managed_ledger undo failed: %v", err)
	}
	mu := resUndo.(map[string]any)
	if _, hasOpID := mu["op_id"]; hasOpID {
		t.Fatalf("managed undo unexpectedly returned top-level op_id: %v", mu)
	}
	if _, hasMsgRef := mu["message_ref"]; hasMsgRef {
		t.Fatalf("managed undo unexpectedly returned message_ref: %v", mu)
	}
	if a.ledgerSnapshot().Rules[r.ID].Status != ledger.StatusActive || !entry.IsPendingDisposition(st.S.Entries[e.ID]) {
		t.Fatalf("managed undo did not restore rule and correction state")
	}
}

func TestDispositionConnectorWithoutManagedLedgerGrantMatchesLegacyByteForByte(t *testing.T) {
	fixedNow := func() time.Time { return time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC) }
	setup := func() (*app, string) {
		r1 := dispRule("rule-legacy-route", ledger.StatusActive)
		r2 := dispRule("rule-legacy-hard", ledger.StatusActive)
		e1 := dispEntry("entry-legacy-route", "2026-12-27")
		e2 := dispEntry("entry-legacy-discard", "2026-12-28")
		a, st := newDispositionApp(t, map[string]*entry.Entry{e1.ID: e1, e2.ID: e2}, r1, r2)
		st.Now = fixedNow
		if err := st.Save(); err != nil {
			t.Fatalf("seed deterministic state.json: %v", err)
		}
		if err := a.ledgerHolder().Update(func(ls *ledger.State) (bool, error) {
			ls.RetirementOpSeq = 100000
			return true, nil
		}); err != nil {
			t.Fatalf("seed deterministic retirement_op_seq: %v", err)
		}
		return a, a.ledgerHolder().Dir()
	}

	aConn, dirConn := setup()
	aLegacy, dirLegacy := setup()

	routeBatch := dispositionArgs{
		LedgerID: dispositionLedgerID,
		Decisions: []dispositionDecision{{
			Action: "route", RuleID: "rule-legacy-route", ExpectedRevision: dispRev(0),
			CorrectionIDs: []string{"entry-legacy-route"},
			Destination: "project", Target: "synth-project", Landed: "recorded in project guide",
		}},
	}
	mixedBatch := dispositionArgs{
		LedgerID: dispositionLedgerID,
		Decisions: []dispositionDecision{
			{Action: "harden", RuleID: "rule-legacy-hard", ExpectedRevision: dispRev(0)},
			{Action: "discard", CorrectionIDs: []string{"entry-legacy-discard"}, Reason: "covered"},
		},
	}

	norm := func(b []byte, pairs [][2]string) []byte {
		s := string(b)
		for _, p := range pairs {
			s = strings.ReplaceAll(s, p[0], p[1])
		}
		return []byte(s)
	}
	assertEqualBytes := func(step string, textConn, textLegacy string, connPairs, legacyPairs [][2]string) {
		t.Helper()
		if !bytes.Equal(norm([]byte(textConn), connPairs), norm([]byte(textLegacy), legacyPairs)) {
			t.Fatalf("%s response text diverged:\nconn=%s\nlegacy=%s", step, textConn, textLegacy)
		}
		for _, file := range []string{"ledger-state.json", "state.json"} {
			bConn, err := os.ReadFile(filepath.Join(dirConn, file))
			if err != nil {
				t.Fatalf("%s read conn %s: %v", step, file, err)
			}
			bLegacy, err := os.ReadFile(filepath.Join(dirLegacy, file))
			if err != nil {
				t.Fatalf("%s read legacy %s: %v", step, file, err)
			}
			if !bytes.Equal(norm(bConn, connPairs), norm(bLegacy, legacyPairs)) {
				t.Fatalf("%s %s diverged byte-for-byte", step, file)
			}
		}
	}
	extractOpID := func(text string) string {
		var p map[string]any
		if err := json.Unmarshal([]byte(text), &p); err != nil {
			t.Fatal(err)
		}
		return p["op_id"].(string)
	}

	// Step 1: Interactive route batch without managed_ledger grant succeeds and matches legacy path byte-for-byte.
	rawRoute, _ := json.Marshal(routeBatch)
	resConn1, err := aConn.connector(t.Context(), "actions.do", dispositionEnvelope("req-no-grant-1", []string{"main"}, routeBatch))
	if err != nil {
		t.Fatalf("no-grant route via connector: %v", err)
	}
	textLegacy1, err := aLegacy.callToolWithMeta(t.Context(), "enkeep_correction_decide", rawRoute, "req-no-grant-1", "", "", nil, "main")
	if err != nil {
		t.Fatalf("legacy route: %v", err)
	}
	textConn1 := resConn1.(map[string]any)["text"].(string)
	opConn1, opLegacy1 := extractOpID(textConn1), extractOpID(textLegacy1)
	if resConn1.(map[string]any)["op_id"] != opConn1 {
		t.Fatalf("no-grant route top-level op_id = %v, want %s", resConn1.(map[string]any)["op_id"], opConn1)
	}
	connPairs := [][2]string{{opConn1, "<OP1>"}}
	legacyPairs := [][2]string{{opLegacy1, "<OP1>"}}
	assertEqualBytes("route", textConn1, textLegacy1, connPairs, legacyPairs)

	// Step 2: Mixed harden+discard batch without managed_ledger grant matches legacy byte-for-byte.
	rawMixed, _ := json.Marshal(mixedBatch)
	resConn2, err := aConn.connector(t.Context(), "actions.do", dispositionEnvelope("req-no-grant-2", []string{"main"}, mixedBatch))
	if err != nil {
		t.Fatalf("no-grant mixed via connector: %v", err)
	}
	textLegacy2, err := aLegacy.callToolWithMeta(t.Context(), "enkeep_correction_decide", rawMixed, "req-no-grant-2", "", "", nil, "main")
	if err != nil {
		t.Fatalf("legacy mixed: %v", err)
	}
	textConn2 := resConn2.(map[string]any)["text"].(string)
	opConn2, opLegacy2 := extractOpID(textConn2), extractOpID(textLegacy2)
	connPairs = append(connPairs, [2]string{opConn2, "<OP2>"})
	legacyPairs = append(legacyPairs, [2]string{opLegacy2, "<OP2>"})
	assertEqualBytes("mixed", textConn2, textLegacy2, connPairs, legacyPairs)

	// Step 3: Undo both batches without managed_ledger grant matches legacy byte-for-byte.
	for i, ids := range [][2]string{{opConn2, opLegacy2}, {opConn1, opLegacy1}} {
		reqID := "req-no-grant-undo-1"
		if i == 1 {
			reqID = "req-no-grant-undo-2"
		}
		undoConn := dispositionArgs{LedgerID: dispositionLedgerID, UndoOpID: ids[0]}
		undoLegacyRaw, _ := json.Marshal(dispositionArgs{LedgerID: dispositionLedgerID, UndoOpID: ids[1]})
		resU, err := aConn.connector(t.Context(), "actions.do", dispositionEnvelope(reqID, []string{"main"}, undoConn))
		if err != nil {
			t.Fatalf("no-grant undo %d via connector: %v", i, err)
		}
		textUL, err := aLegacy.callToolWithMeta(t.Context(), "enkeep_correction_decide", undoLegacyRaw, reqID, "", "", nil, "main")
		if err != nil {
			t.Fatalf("legacy undo %d: %v", i, err)
		}
		assertEqualBytes("undo", resU.(map[string]any)["text"].(string), textUL, connPairs, legacyPairs)
	}
}
