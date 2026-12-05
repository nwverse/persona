package reconcile

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

func fullTestCredentials(r *http.Request) bool {
	role := r.Header.Get("X-Persona-Role")
	return role == "" || role == "full"
}

func proposalRequestForTest(todoID, action string, proposalID any, role string) (*httptest.ResponseRecorder, *http.Request) {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+todoID+"/reconcile/"+action,
		strings.NewReader(`{"proposal_id":`+strconvQuote(fmt.Sprint(proposalID))+`}`))
	req.SetPathValue("id", todoID)
	req.Header.Set("X-Persona-Role", role)
	return httptest.NewRecorder(), req
}

func strconvQuote(s string) string {
	encoded, _ := json.Marshal(s)
	return string(encoded)
}

func TestDismissIsFullCredentialAndIdempotentAcrossSweeps(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	h := newHarness(db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour)}, now)
	h.store.blockers["todo_1"] = []db.TodoBlockerRow{{ID: "b1", State: db.TodoBlockerStateSatisfied, ResolvedAt: timePointer(now.Add(-time.Minute))}}
	if err := h.reconciler.Reconcile(context.Background(), h.store.todos["todo_1"], ModeRepair, false); err != nil {
		t.Fatal(err)
	}
	proposal := h.store.proposal(t)
	handler := DismissHandler(h.store, fullTestCredentials)
	w, req := proposalRequestForTest("todo_1", "dismiss", proposal.ID, "extension")
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden || h.store.proposal(t).State != db.TodoReconcileProposalProposed {
		t.Fatalf("extension dismiss status=%d state=%s", w.Code, h.store.proposal(t).State)
	}
	w, req = proposalRequestForTest("todo_1", "dismiss", proposal.ID, "full")
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("dismiss status=%d body=%s", w.Code, w.Body.String())
	}
	var first proposalAction
	if err := json.Unmarshal(w.Body.Bytes(), &first); err != nil || !first.Changed || first.Proposal.State != db.TodoReconcileProposalDismissed {
		t.Fatalf("first dismiss=%+v err=%v", first, err)
	}
	decidedAt := first.Proposal.DecidedAt
	for range 3 {
		if err := h.reconciler.Reconcile(context.Background(), h.store.todos["todo_1"], ModeAuto, true); err != nil {
			t.Fatalf("later sweep: %v", err)
		}
		w, req = proposalRequestForTest("todo_1", "dismiss", proposal.ID, "full")
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("dismiss replay status=%d", w.Code)
		}
		var replay proposalAction
		if err := json.Unmarshal(w.Body.Bytes(), &replay); err != nil || replay.Changed || replay.Proposal.DecidedAt.IsZero() || !replay.Proposal.DecidedAt.Equal(decidedAt) {
			t.Fatalf("replay=%+v err=%v want decided_at=%v", replay, err, decidedAt)
		}
	}
	if len(h.store.proposals) != 1 || len(h.closes) != 0 || h.store.todos["todo_1"].DoneAt != nil {
		t.Fatalf("dismissal was not idempotent: proposals=%d closes=%d", len(h.store.proposals), len(h.closes))
	}
}

func TestConfirmRunsOwnerPathOnceAndNotAfterReopen(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	h := newHarness(db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour)}, now)
	proposal, err := h.reconciler.ExternalAttestation(context.Background(), ModeRepair, false, h.attestation("todo_1"))
	if err != nil || proposal == nil {
		t.Fatalf("proposal=%+v err=%v", proposal, err)
	}
	confirmCalls := 0
	handler := ConfirmHandler(h.store, fullTestCredentials, func(_ context.Context, decision db.TodoDecisionRow) error {
		confirmCalls++
		if got := h.store.proposal(t).State; got != db.TodoReconcileProposalConfirmed {
			t.Fatalf("close callback ran before durable confirmation: %q", got)
		}
		row := h.store.todos[string(decision.TodoID)]
		row.DoneAt = &now
		h.store.todos[string(decision.TodoID)] = row
		return nil
	}, func(context.Context, string) {})
	w, req := proposalRequestForTest("todo_1", "confirm", proposal.ID, "extension")
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden || confirmCalls != 0 {
		t.Fatalf("extension confirm status=%d calls=%d", w.Code, confirmCalls)
	}
	w, req = proposalRequestForTest("todo_1", "confirm", proposal.ID, "full")
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK || confirmCalls != 1 {
		t.Fatalf("confirm status=%d body=%s calls=%d", w.Code, w.Body.String(), confirmCalls)
	}
	var action proposalAction
	if err := json.Unmarshal(w.Body.Bytes(), &action); err != nil || !action.Changed || action.Proposal.State != db.TodoReconcileProposalConfirmed {
		t.Fatalf("action=%+v err=%v", action, err)
	}
	reopened := now.Add(time.Minute)
	row := h.store.todos["todo_1"]
	row.DoneAt, row.ReopenedAt = nil, &reopened
	h.store.todos["todo_1"] = row
	for range 2 {
		w, req = proposalRequestForTest("todo_1", "confirm", proposal.ID, "full")
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK || confirmCalls != 1 {
			t.Fatalf("confirmed replay status=%d calls=%d", w.Code, confirmCalls)
		}
	}
	if h.store.todos["todo_1"].DoneAt != nil {
		t.Fatal("confirmed evidence replay closed the reopened todo")
	}
}

func TestDismissedProposalCannotBeConfirmed(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	h := newHarness(db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour)}, now)
	proposal, _ := h.reconciler.ExternalAttestation(context.Background(), ModeRepair, false, h.attestation("todo_1"))
	w, req := proposalRequestForTest("todo_1", "dismiss", proposal.ID, "full")
	DismissHandler(h.store, fullTestCredentials).ServeHTTP(w, req)
	called := false
	w, req = proposalRequestForTest("todo_1", "confirm", proposal.ID, "full")
	ConfirmHandler(h.store, fullTestCredentials, func(context.Context, db.TodoDecisionRow) error { called = true; return nil }, nil).ServeHTTP(w, req)
	if w.Code != http.StatusConflict || called {
		t.Fatalf("dismissed confirm status=%d called=%v", w.Code, called)
	}
}

func TestProposalHandlersFailClosedWithoutCredentialsOrStore(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"proposal_id":"rcp_1"}`))
	req.SetPathValue("id", "todo_1")
	w := httptest.NewRecorder()
	ConfirmHandler(nil, nil, nil, nil).ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("nil credentials status=%d", w.Code)
	}
	w = httptest.NewRecorder()
	DismissHandler(nil, fullTestCredentials).ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil store status=%d", w.Code)
	}
}

func TestListProposalsProjectsOnlyProposedRows(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	h := newHarness(db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour)}, now)
	in := h.attestation("todo_1")
	first, _ := h.reconciler.ExternalAttestation(context.Background(), ModeRepair, false, in)
	in.ExternalRef, in.ProofURL = "run-2", "https://proof.example/run-2"
	second, _ := h.reconciler.ExternalAttestation(context.Background(), ModeRepair, false, in)
	list, err := ListProposals(context.Background(), h.store, "todo_1")
	if err != nil || len(list) != 2 {
		t.Fatalf("list=%+v err=%v", list, err)
	}
	w, req := proposalRequestForTest("todo_1", "dismiss", first.ID, "full")
	DismissHandler(h.store, fullTestCredentials).ServeHTTP(w, req)
	list, err = ListProposals(context.Background(), h.store, "todo_1")
	if err != nil || len(list) != 1 || list[0].ID != second.ID {
		t.Fatalf("after dismiss list=%+v err=%v", list, err)
	}
}

func TestProposalDecisionUsesManualOwnerEvidence(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	h := newHarness(db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour)}, now)
	proposal, _ := h.reconciler.ExternalAttestation(context.Background(), ModeRepair, false, h.attestation("todo_1"))
	decision := OwnerDecision(*proposal, "dec_owner", now)
	if decision.Source != db.DecisionManual || decision.SourceMachine != "" || decision.SourceSession != "" ||
		decision.SourceMessage != "reconcile:"+string(proposal.ID) || !strings.Contains(decision.Reason, proposal.ProofRef) {
		t.Fatalf("decision=%+v", decision)
	}
}
