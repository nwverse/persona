package taskworkspace

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

type fakeMergeDeliveryPort struct {
	modapi.WorkspaceConfigPort
	found        bool
	delivery     modapi.WorkspaceMergeDelivery
	err          error
	confirmCalls int
}

func (f *fakeMergeDeliveryPort) ConfirmWorkspaceMerge(_ context.Context, _ modapi.WorkspaceTaskID, _ modapi.WorkspaceMergeProof) (modapi.WorkspaceMergeDelivery, bool, error) {
	f.confirmCalls++
	if f.err != nil {
		return modapi.WorkspaceMergeDelivery{}, false, f.err
	}
	if !f.found {
		return modapi.WorkspaceMergeDelivery{}, false, nil
	}
	return f.delivery, true, nil
}

// mergeEventFixture arms the owned task with the separate event grant and a
// manager delivery adapter that confirms the same proof and lineage.
func mergeEventFixture(t *testing.T) (*okrStore, *fakeSchedulePort, *fakeMergeDeliveryPort, collectionBinding, modapi.WorkspaceMergeProof) {
	t.Helper()
	s, port, b := manualFixture(t)
	key := collectionKey(b.Direction, b.Tenure)
	cur, err := port.Inspect(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	cur.GrantedEvent = mergeCollectionEvent
	cur.EventSince = s.now().Add(-time.Hour)
	port.tasks[key] = cur

	proof := mergeCandidateForTest(s).proof
	delivery := modapi.WorkspaceMergeDelivery{
		TodoID: modapi.WorkspaceTaskID("todo-1"),
		Proof:  proof,
		Lineage: []modapi.WorkspaceMergeLineage{{
			Direction: modapi.WorkspaceDirectionID(b.Direction),
			Tenure:    modapi.WorkspaceTenureID(b.Tenure),
		}},
	}
	adapter := &fakeMergeDeliveryPort{found: true, delivery: delivery}
	s.delivery = adapter
	return s, port, adapter, b, proof
}

func mergeEvent(t *testing.T, proof modapi.WorkspaceMergeProof, lineages ...modapi.WorkspaceMergeLineage) modapi.Event {
	t.Helper()
	if len(lineages) == 0 {
		lineages = []modapi.WorkspaceMergeLineage{{
			Direction: modapi.WorkspaceDirectionID("direction"),
			Tenure:    modapi.WorkspaceTenureID("term"),
		}}
	}
	return modapi.Event{
		Name: modapi.WorkspaceDeliveryMergedEvent,
		WorkspaceMerge: &modapi.WorkspaceMergeDelivery{
			TodoID:  "todo-1",
			Proof:   proof,
			Lineage: lineages,
		},
	}
}

func TestMergeEventCommitsOnceAndDedupsSameDelivery(t *testing.T) {
	ctx := t.Context()
	s, port, _, b, proof := mergeEventFixture(t)
	port.runPayload = manualPayload(t, s)

	if err := s.HandleEvent(ctx, mergeEvent(t, proof)); err != nil {
		t.Fatalf("handle event: %v", err)
	}
	if len(port.eventCalls) != 1 {
		t.Fatalf("event runs = %+v", port.eventCalls)
	}
	rows, err := s.loadObservations(ctx, b.Direction, b.Tenure, "cycle")
	if err != nil || len(rows) != 1 {
		t.Fatalf("observations=%d err=%v", len(rows), err)
	}
	admission, err := s.loadMergeEvent(ctx, b.Direction, b.Tenure, port.eventCalls[0].eventKey)
	if err != nil || admission == nil || admission.State != modapi.ManualStateCommitted {
		t.Fatalf("admission=%+v err=%v", admission, err)
	}

	// Repeated observation of the same canonical change and landing revision
	// never starts a second node run or ledger batch.
	if err := s.HandleEvent(ctx, mergeEvent(t, proof)); err != nil {
		t.Fatalf("duplicate event: %v", err)
	}
	if len(port.eventCalls) != 1 {
		t.Fatalf("duplicate started %d runs", len(port.eventCalls))
	}
	rows, err = s.loadObservations(ctx, b.Direction, b.Tenure, "cycle")
	if err != nil || len(rows) != 1 {
		t.Fatalf("after duplicate observations=%d err=%v", len(rows), err)
	}
}

func TestMergeEventUnknownOutcomeNeverReplays(t *testing.T) {
	ctx := t.Context()
	s, port, _, b, proof := mergeEventFixture(t)
	port.runUnknown = true
	port.runErr = errors.New("scheduled script completion unknown")

	if err := s.HandleEvent(ctx, mergeEvent(t, proof)); err != nil {
		t.Fatalf("handle event: %v", err)
	}
	if len(port.eventCalls) != 1 {
		t.Fatalf("event runs = %d", len(port.eventCalls))
	}
	admission, err := s.loadMergeEvent(ctx, b.Direction, b.Tenure, port.eventCalls[0].eventKey)
	if err != nil || admission == nil || admission.State != modapi.ManualStateUnknown {
		t.Fatalf("admission=%+v err=%v", admission, err)
	}

	if err := s.HandleEvent(ctx, mergeEvent(t, proof)); err != nil {
		t.Fatalf("replay event: %v", err)
	}
	if len(port.eventCalls) != 1 {
		t.Fatalf("unknown admission was replayed: %d runs", len(port.eventCalls))
	}
	rows, err := s.loadObservations(ctx, b.Direction, b.Tenure, "cycle")
	if err != nil || len(rows) != 0 {
		t.Fatalf("unknown run wrote observations=%d err=%v", len(rows), err)
	}
}

func TestMergeEventConflictAndMissingProofRejectedAtDispatch(t *testing.T) {
	for _, tc := range []struct {
		name string
		mut  func(*fakeMergeDeliveryPort, modapi.WorkspaceMergeProof)
	}{
		{name: "missing proof", mut: func(f *fakeMergeDeliveryPort, _ modapi.WorkspaceMergeProof) { f.found = false }},
		{name: "conflicting landing", mut: func(f *fakeMergeDeliveryPort, proof modapi.WorkspaceMergeProof) {
			f.delivery.Proof = proof
			f.delivery.Proof.ResultOID = "3333333333333333333333333333333333333333"
		}},
		{name: "changed lineage", mut: func(f *fakeMergeDeliveryPort, _ modapi.WorkspaceMergeProof) {
			f.delivery.Lineage = []modapi.WorkspaceMergeLineage{{Direction: "other", Tenure: "other-term"}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			s, port, adapter, b, proof := mergeEventFixture(t)
			tc.mut(adapter, proof)
			if err := s.HandleEvent(ctx, mergeEvent(t, proof)); err != nil {
				t.Fatalf("ineligible event must be silent: %v", err)
			}
			if len(port.eventCalls) != 1 {
				t.Fatalf("dispatch calls = %d, want 1 rejected attempt", len(port.eventCalls))
			}
			admission, loadErr := s.loadMergeEvent(ctx, b.Direction, b.Tenure, port.eventCalls[0].eventKey)
			if loadErr != nil || admission == nil {
				t.Fatalf("admission missing: %v", loadErr)
			}
			if admission.State != modapi.ManualStateFailed || admission.Reason != "not_eligible" {
				t.Fatalf("admission=%+v", admission)
			}
			rows, err := s.loadObservations(ctx, b.Direction, b.Tenure, "cycle")
			if err != nil || len(rows) != 0 {
				t.Fatalf("rejected dispatch wrote observations=%d err=%v", len(rows), err)
			}
		})
	}
}

func TestMergeEventAmbiguousLineageNeverInspectsSchedule(t *testing.T) {
	ctx := t.Context()
	s, port, _, _, proof := mergeEventFixture(t)
	before := port.inspects
	ambiguous := mergeEvent(t, proof,
		modapi.WorkspaceMergeLineage{Direction: "direction", Tenure: "term"},
		modapi.WorkspaceMergeLineage{Direction: "other", Tenure: "other-term"})
	if err := s.HandleEvent(ctx, ambiguous); err != nil {
		t.Fatalf("ambiguous event: %v", err)
	}
	if port.inspects != before {
		t.Fatalf("ambiguous lineage inspected schedule %d times", port.inspects-before)
	}
	if len(port.eventCalls) != 0 {
		t.Fatalf("ambiguous lineage started %d runs", len(port.eventCalls))
	}
}

func TestMergeEventManualGrantDoesNotAuthorizeEvent(t *testing.T) {
	ctx := t.Context()
	s, port, _, _, proof := mergeEventFixture(t)
	key := collectionKey("direction", "term")
	cur, err := port.Inspect(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	cur.GrantedEvent = ""
	port.tasks[key] = cur

	if err := s.HandleEvent(ctx, mergeEvent(t, proof)); err != nil {
		t.Fatalf("event without grant: %v", err)
	}
	if len(port.eventCalls) != 0 {
		t.Fatalf("manual-only approval started %d runs", len(port.eventCalls))
	}
}

func TestMergeEventRejectsDeliveryBeforeEnabledPeriod(t *testing.T) {
	ctx := t.Context()
	s, port, _, _, proof := mergeEventFixture(t)
	key := collectionKey("direction", "term")
	cur, _ := port.Inspect(ctx, key)
	cur.EventSince = s.now().Add(time.Hour)
	port.tasks[key] = cur

	if err := s.HandleEvent(ctx, mergeEvent(t, proof)); err != nil {
		t.Fatalf("old delivery: %v", err)
	}
	if len(port.eventCalls) != 0 {
		t.Fatalf("closed-window delivery started %d runs", len(port.eventCalls))
	}
}

func TestMergeEventRevokedPermissionStopsBeforeRun(t *testing.T) {
	ctx := t.Context()
	s, port, _, b, proof := mergeEventFixture(t)
	if _, err := s.setControls(ctx, controlsPatch(b, false)); err != nil {
		t.Fatal(err)
	}
	if err := s.HandleEvent(ctx, mergeEvent(t, proof)); err != nil {
		t.Fatalf("revoked event: %v", err)
	}
	if len(port.eventCalls) != 0 {
		t.Fatalf("revoked permission started %d runs", len(port.eventCalls))
	}
}

func TestMergeEventCoalescesConcurrentDifferentDeliveries(t *testing.T) {
	ctx := t.Context()
	s, port, _, b, proof := mergeEventFixture(t)
	port.runPayload = manualPayload(t, s)

	entered := make(chan struct{})
	release := make(chan struct{})
	port.holdAfterDispatch = entered
	port.releaseArtifact = release

	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		_ = s.HandleEvent(ctx, mergeEvent(t, proof))
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("first event did not reach dispatch")
	}

	other := proof
	other.PRURL = proof.Repository.CanonicalURL + "/pull/43"
	other.ResultOID = "3333333333333333333333333333333333333333"
	other.MergedAt = proof.MergedAt.Add(time.Minute)
	if err := s.HandleEvent(ctx, mergeEvent(t, other)); err != nil {
		t.Fatalf("coalesced event: %v", err)
	}
	if len(port.eventCalls) != 1 {
		t.Fatalf("concurrent delivery started %d runs, want 1", len(port.eventCalls))
	}

	close(release)
	<-firstDone
	rows, err := s.loadObservations(ctx, b.Direction, b.Tenure, "cycle")
	if err != nil || len(rows) != 1 {
		t.Fatalf("observations=%d err=%v", len(rows), err)
	}
}

func TestMergeEventIgnoresUnknownNamesAndMalformedPayload(t *testing.T) {
	ctx := t.Context()
	s, port, _, _, _ := mergeEventFixture(t)
	if err := s.HandleEvent(ctx, modapi.Event{Name: "other.event"}); err != nil {
		t.Fatalf("unknown name: %v", err)
	}
	if err := s.HandleEvent(ctx, modapi.Event{Name: modapi.WorkspaceDeliveryMergedEvent}); err != nil {
		t.Fatalf("nil delivery: %v", err)
	}
	if len(port.eventCalls) != 0 {
		t.Fatalf("malformed event started %d runs", len(port.eventCalls))
	}
}

func controlsPatch(b collectionBinding, authorized bool) okrwire.ControlsPatch {
	return okrwire.ControlsPatch{
		DirectionID:          okrwire.DirectionID(b.Direction),
		TenureID:             okrwire.TenureID(b.Tenure),
		CollectionAuthorized: &authorized,
	}
}
