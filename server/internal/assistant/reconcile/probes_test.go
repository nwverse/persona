package reconcile

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

func TestBuiltInPRProbesUseOnlyDeterministicCachedFacts(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	t.Run("cached merged PR", func(t *testing.T) {
		h := newHarness(db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour)}, now)
		h.pr = func(context.Context, db.TodoRow) ([]PRFact, bool, error) {
			return []PRFact{{URL: "https://forge.example/pr/1", Merged: true, ObservedAt: now.Add(-time.Minute)}}, true, nil
		}
		if err := h.reconciler.Reconcile(context.Background(), h.store.todos["todo_1"], ModeRepair, false); err != nil {
			t.Fatal(err)
		}
		p := h.store.proposal(t)
		if p.EvidenceKind != KindPRMerged || p.ProofRef != "https://forge.example/pr/1" || len(h.closes) != 0 {
			t.Fatalf("proposal=%+v closes=%d", p, len(h.closes))
		}
	})
	t.Run("persisted follow-up cache", func(t *testing.T) {
		h := newHarness(db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour)}, now)
		h.store.observations["todo_1"] = []db.TodoPRMergeObservation{{TodoID: "todo_1", URL: "https://forge.example/pr/2",
			State: "merged", ObservedAt: timePointer(now.Add(-time.Minute))}}
		if err := h.reconciler.Reconcile(context.Background(), h.store.todos["todo_1"], ModeRepair, false); err != nil {
			t.Fatal(err)
		}
		if got := h.store.proposal(t).EvidenceKind; got != KindPRMerged {
			t.Fatalf("kind=%q", got)
		}
	})
	t.Run("one of two still open", func(t *testing.T) {
		h := newHarness(db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour)}, now)
		h.pr = func(context.Context, db.TodoRow) ([]PRFact, bool, error) {
			return []PRFact{{URL: "https://forge.example/pr/1", Merged: true, ObservedAt: now},
				{URL: "https://forge.example/pr/2", State: "open", ObservedAt: now}}, true, nil
		}
		if err := h.reconciler.Reconcile(context.Background(), h.store.todos["todo_1"], ModeAuto, true); err != nil {
			t.Fatal(err)
		}
		h.assertNoAction(t)
	})
	t.Run("stale persisted state without timestamp", func(t *testing.T) {
		h := newHarness(db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour)}, now)
		h.store.observations["todo_1"] = []db.TodoPRMergeObservation{{TodoID: "todo_1", URL: "https://forge.example/pr/2", State: "merged"}}
		if err := h.reconciler.Reconcile(context.Background(), h.store.todos["todo_1"], ModeAuto, true); err != nil {
			t.Fatal(err)
		}
		h.assertNoAction(t)
	})
}

func TestBuiltInBlockerProbeRequiresEveryBindingResolved(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		blockers []db.TodoBlockerRow
		want     bool
	}{
		{name: "all resolved", want: true, blockers: []db.TodoBlockerRow{
			{ID: "b1", State: db.TodoBlockerStateSatisfied, ResolvedAt: timePointer(now.Add(-2 * time.Minute))},
			{ID: "b2", State: db.TodoBlockerStateSatisfied, ResolvedAt: timePointer(now.Add(-time.Minute))},
		}},
		{name: "active", blockers: []db.TodoBlockerRow{{ID: "b1", State: db.TodoBlockerStateActive}}},
		{name: "cancelled is not resolved", blockers: []db.TodoBlockerRow{{ID: "b1", State: db.TodoBlockerStateCancelled, ResolvedAt: timePointer(now)}}},
		{name: "resolved without evidence time", blockers: []db.TodoBlockerRow{{ID: "b1", State: db.TodoBlockerStateSatisfied}}},
		{name: "mixed", blockers: []db.TodoBlockerRow{{ID: "b1", State: db.TodoBlockerStateSatisfied, ResolvedAt: timePointer(now)}, {ID: "b2", State: db.TodoBlockerStateActive}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour)}, now)
			h.store.blockers["todo_1"] = tc.blockers
			if err := h.reconciler.Reconcile(context.Background(), h.store.todos["todo_1"], ModeRepair, false); err != nil {
				t.Fatal(err)
			}
			if !tc.want {
				h.assertNoAction(t)
				return
			}
			p := h.store.proposal(t)
			if p.EvidenceKind != KindBlockerResolved || p.ExternalRef != "b1,b2" || !p.ObservedAt.Equal(now.Add(-time.Minute)) {
				t.Fatalf("proposal=%+v", p)
			}
		})
	}
}

func TestMachineOnlineProbeRequiresExplicitOfflineWatch(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	bound := db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour), WaitingKind: db.WaitingKindExternal, WaitingOn: "machine_offline",
		Responsible: &db.TodoResponsible{Kind: db.ResponsibleSession, MachineID: "machine-a"}}
	for _, tc := range []struct {
		name    string
		row     db.TodoRow
		online  bool
		err     error
		want    bool
		nilHook bool
	}{
		{name: "bound and online", row: bound, online: true, want: true},
		{name: "bound but offline", row: bound},
		{name: "bound but probe error", row: bound, online: true, err: errors.New("machine state unavailable")},
		{name: "bound without reader", row: bound, online: true, nilHook: true},
		{name: "responsible machine alone is not a watch", row: db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour),
			Responsible: &db.TodoResponsible{Kind: db.ResponsibleSession, MachineID: "machine-a"}}, online: true},
		{name: "waiting text alone is not a binding", row: db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour),
			WaitingKind: db.WaitingKindExternal, WaitingOn: "machine_offline"}, online: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(tc.row, now)
			if !tc.nilHook {
				h.machine = func(_ context.Context, id string) (bool, error) {
					if id != "machine-a" {
						t.Fatalf("machine id=%q", id)
					}
					return tc.online, tc.err
				}
			} else {
				h.reconciler.machine = nil
			}
			if err := h.reconciler.Reconcile(context.Background(), tc.row, ModeRepair, false); err != nil {
				t.Fatal(err)
			}
			if !tc.want {
				h.assertNoAction(t)
				return
			}
			if got := h.store.proposal(t).EvidenceKind; got != KindMachineOnline {
				t.Fatalf("kind=%q", got)
			}
		})
	}
}

func TestAnyApplicableProbeFailureSuppressesOtherGradeA(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name       string
		blockerErr error
		observeErr error
		blockers   []db.TodoBlockerRow
	}{
		{name: "blocker read error", blockerErr: errors.New("blocker cache unavailable")},
		{name: "follow-up read error", observeErr: errors.New("follow-up cache unavailable")},
		{name: "active blocker", blockers: []db.TodoBlockerRow{{ID: "active", State: db.TodoBlockerStateActive}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour)}, now)
			h.pr = func(context.Context, db.TodoRow) ([]PRFact, bool, error) {
				return []PRFact{{URL: "https://forge.example/pr/1", Merged: true, ObservedAt: now}}, true, nil
			}
			h.store.blockerErr, h.store.observedErr, h.store.blockers["todo_1"] = tc.blockerErr, tc.observeErr, tc.blockers
			if err := h.reconciler.Reconcile(context.Background(), h.store.todos["todo_1"], ModeAuto, true); err != nil {
				t.Fatal(err)
			}
			h.assertNoAction(t)
		})
	}
}

func TestRecipientInvalidIsStickyObservationOnly(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		mode string
		code int
		want bool
	}{
		{name: "inactive repair", mode: ModeRepair, code: 311176, want: true},
		{name: "unreachable auto", mode: ModeAuto, code: 230006, want: true},
		{name: "recipient refused", mode: ModeRepair, code: 230013, want: true},
		{name: "observe", mode: ModeObserve, code: 311176},
		{name: "off", mode: ModeOff, code: 311176},
		{name: "rate limited", mode: ModeRepair, code: 429},
		{name: "server error", mode: ModeRepair, code: 503},
		{name: "chat refusal", mode: ModeRepair, code: 230002},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-time.Hour)}, now)
			if err := h.reconciler.RecipientInvalid(context.Background(), "todo_1", tc.mode, tc.code); err != nil {
				t.Fatal(err)
			}
			row := h.store.todos["todo_1"]
			if row.DoneAt != nil || len(h.closes) != 0 || len(h.store.proposals) != 0 {
				t.Fatalf("recipient report changed completion: row=%+v closes=%d", row, len(h.closes))
			}
			if tc.want && (row.LifecycleState != db.ItemLifecycleRecipientInvalid || len(h.store.recipientMark) != 1) {
				t.Fatalf("row=%+v marks=%v", row, h.store.recipientMark)
			}
			if !tc.want && (row.LifecycleState != "" || len(h.store.recipientMark) != 0) {
				t.Fatalf("unexpected recipient state: row=%+v marks=%v", row, h.store.recipientMark)
			}
		})
	}
}

func TestExternalAttestationRejectsUnverifiableOrWrongRound(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		mutate func(*ExternalAttestation)
	}{
		{name: "missing proof", mutate: func(in *ExternalAttestation) { in.ProofURL = "" }},
		{name: "http proof", mutate: func(in *ExternalAttestation) { in.ProofURL = "http://proof.example/run-1" }},
		{name: "proof credentials", mutate: func(in *ExternalAttestation) { in.ProofURL = "https://user:pass@proof.example/run-1" }},
		{name: "missing source", mutate: func(in *ExternalAttestation) { in.Source = "" }},
		{name: "missing external ref", mutate: func(in *ExternalAttestation) { in.ExternalRef = "" }},
		{name: "missing summary", mutate: func(in *ExternalAttestation) { in.Summary = "" }},
		{name: "zero observation", mutate: func(in *ExternalAttestation) { in.ObservedAt = time.Time{} }},
		{name: "before todo", mutate: func(in *ExternalAttestation) { in.ObservedAt = now.Add(-3 * time.Hour) }},
		{name: "future observation", mutate: func(in *ExternalAttestation) { in.ObservedAt = now.Add(time.Hour) }},
		{name: "oversized proof", mutate: func(in *ExternalAttestation) { in.ProofURL = "https://proof.example/" + strings.Repeat("a", 2050) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour)}, now)
			in := h.attestation("todo_1")
			tc.mutate(&in)
			proposal, err := h.reconciler.ExternalAttestation(context.Background(), ModeAuto, true, in)
			if err != nil || proposal != nil {
				t.Fatalf("proposal=%+v err=%v", proposal, err)
			}
			h.assertNoAction(t)
		})
	}
}

func TestEvidenceIdentityIgnoresSummaryAndObservationTime(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	h := newHarness(db.TodoRow{ID: "todo_1", CreatedAt: now.Add(-2 * time.Hour)}, now)
	in := h.attestation("todo_1")
	first, err := h.reconciler.ExternalAttestation(context.Background(), ModeRepair, false, in)
	if err != nil || first == nil {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	in.Summary, in.ObservedAt = "A refreshed summary of the same receipt", now
	second, err := h.reconciler.ExternalAttestation(context.Background(), ModeRepair, false, in)
	if err != nil || second == nil || second.ID != first.ID || len(h.store.proposals) != 1 {
		t.Fatalf("second=%+v err=%v proposals=%d", second, err, len(h.store.proposals))
	}
	in.ExternalRef = "run-2"
	in.ProofURL = "https://proof.example/run-2"
	third, err := h.reconciler.ExternalAttestation(context.Background(), ModeRepair, false, in)
	if err != nil || third == nil || third.ID == first.ID || len(h.store.proposals) != 2 {
		t.Fatalf("new evidence was suppressed: third=%+v err=%v proposals=%d", third, err, len(h.store.proposals))
	}
	if strings.TrimSpace(third.EvidenceFingerprint) == first.EvidenceFingerprint {
		t.Fatal("new external ref retained the old fingerprint")
	}
}

func timePointer(at time.Time) *time.Time { return &at }
