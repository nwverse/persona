package taskworkspace

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

func readBindingView(t *testing.T, s *okrStore, b collectionBinding) *okrwire.CollectionBindingView {
	t.Helper()
	board, err := s.board(t.Context(), okrwire.DirectionQuery{DirectionID: okrwire.DirectionID(b.Direction), TenureID: okrwire.TenureID(b.Tenure)})
	if err != nil {
		t.Fatal(err)
	}
	return board.CollectionBinding
}

func TestBoardCollectionRequiresCurrentAuthorizedBinding(t *testing.T) {
	ctx := t.Context()
	for _, status := range []okrwire.CycleStatus{okrwire.CycleStatusPaused, okrwire.CycleStatusDraft} {
		s, f, b := collectionStore(t, status)
		if v := readBindingView(t, s, b); v != nil || f.reads != 0 {
			t.Fatalf("inactive view=%+v, inspections=%d", v, f.reads)
		}
	}
	s, f, b := collectionStore(t, okrwire.CycleStatusActive)
	if v := readBindingView(t, s, b); v == nil || v.State != okrwire.BindingMissing || f.reads != 0 {
		t.Fatalf("unbound view=%+v, inspections=%d", v, f.reads)
	}
	bindForTest(t, s, f, b)
	f.schedule.NextRunAt = s.now().Add(time.Hour)
	f.schedule.Generation++
	if v := readBindingView(t, s, b); v == nil || v.State != okrwire.BindingUnavailable || !v.NextRunAt.IsZero() {
		t.Fatalf("stale task leaked timing: %+v", v)
	}
	f.schedule.Generation--
	f.seat.TenureID = "another"
	if v := readBindingView(t, s, b); v == nil || v.State != okrwire.BindingUnavailable {
		t.Fatalf("old tenure is live: %+v", v)
	}
	f.seat.TenureID = "term"
	if _, err := s.setControls(ctx, okrwire.ControlsPatch{DirectionID: "direction", TenureID: "term", CollectionAuthorized: okrBool(false)}); err != nil {
		t.Fatal(err)
	}
	before := f.reads
	if v := readBindingView(t, s, b); v == nil || v.State != okrwire.BindingOff || f.reads != before {
		t.Fatalf("revoked view=%+v, inspections=%d", v, f.reads-before)
	}
}

func TestBoardMeasurementNeedsCommittedBoundReceipt(t *testing.T) {
	ctx := t.Context()
	s, f, b := collectionStore(t, okrwire.CycleStatusActive)
	ticket := bindForTest(t, s, f, b)
	f.schedule.NextRunAt = s.now().Add(time.Hour)
	f.schedule.LastAttemptAt = s.now().Add(-time.Minute)
	imported := benchmarkArtifactRequest(b.Direction, b.Tenure, "cycle", "separate", "linux-amd64", s.now(), "primary", 97)
	if _, err := s.ingestArtifact(ctx, imported); err != nil {
		t.Fatal(err)
	}
	view := readBindingView(t, s, b)
	if view == nil || view.State != okrwire.BindingLive || !view.NextRunAt.Equal(f.schedule.NextRunAt) || !view.LastAttemptAt.Equal(f.schedule.LastAttemptAt) || !view.LastMeasuredAt.IsZero() {
		t.Fatalf("scheduler or manual import reported a bound measurement: %+v", view)
	}
	report := collectionBenchmark(s)
	report.MeasuredAt = s.now().Add(-2 * time.Minute)
	for _, run := range []string{"first", "first", "late"} {
		in := report
		if run == "late" {
			in.MeasuredAt = in.MeasuredAt.Add(-time.Hour)
		}
		if _, err := s.ingestBoundArtifact(ctx, ticket, run, in); err != nil {
			t.Fatal(err)
		}
	}
	view = readBindingView(t, s, b)
	if view == nil || !view.LastMeasuredAt.Equal(report.MeasuredAt) {
		t.Fatalf("committed timestamp regressed: %+v", view)
	}
	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"owner_key", "task_id", "generation", "activation", "script", "artifact_id"} {
		if strings.Contains(string(raw), name) {
			t.Fatalf("private field %q in %s", name, raw)
		}
	}
}
