package taskworkspace

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

// ---- P1-1: in-place slice aliasing must not make a patch look like a replay ----

func TestPatchExistingKRAndMetricPersistsWithOneRevision(t *testing.T) {
	_, store, _, _ := newTestStore(t)
	newSeededOKR(t, store)
	if _, err := store.saveMetrics(t.Context(), metricsSaveInput{
		DirectionID: "dir-legacy", Enabled: boolPtr(true),
		Metrics: &[]metricPatch{{ID: "m1", Title: strPtr("Score")}},
	}); err != nil {
		t.Fatal(err)
	}

	krPatch := &[]keyResultPatch{{
		ID: "kr1", Status: optionalStringStatus("met"), Criteria: &[]string{"c1"},
		LinkedTaskIDs: &[]string{"task-1"},
	}}
	res, err := store.saveOKR(t.Context(), okrSaveInput{
		DirectionID: "dir-legacy", KeyResults: krPatch,
	})
	if err != nil {
		t.Fatalf("patch KR: %v", err)
	}
	if res.Replayed || res.Revision != 2 {
		t.Fatalf("KR patch result = %+v, want revision 2 and not replayed", res)
	}
	okr, _, _ := store.loadOKR(t.Context(), "dir-legacy")
	if len(okr.KeyResults) != 1 || okr.KeyResults[0].Status != "met" ||
		len(okr.KeyResults[0].Criteria) != 1 || okr.KeyResults[0].LinkedTaskIDs[0] != "task-1" {
		t.Fatalf("KR patch not persisted: %+v", okr.KeyResults)
	}

	metricPatch := &[]metricPatch{{ID: "m1", Target: optionalFloat(80)}}
	mres, err := store.saveMetrics(t.Context(), metricsSaveInput{
		DirectionID: "dir-legacy", Metrics: metricPatch,
	})
	if err != nil {
		t.Fatalf("patch metric target: %v", err)
	}
	if mres.Replayed || mres.Revision != 2 {
		t.Fatalf("metric patch result = %+v", mres)
	}
	metrics, _, _ := store.loadMetrics(t.Context(), "dir-legacy")
	if metrics.Metrics[0].Target == nil || *metrics.Metrics[0].Target != 80 {
		t.Fatalf("metric target not persisted: %+v", metrics.Metrics[0])
	}
}

func optionalStringStatus(v string) optionalNullable[string] {
	var o optionalNullable[string]
	_ = o.UnmarshalJSON([]byte(`"` + v + `"`))
	return o
}

func optionalFloat(v float64) optionalNullable[float64] {
	var o optionalNullable[float64]
	_ = o.UnmarshalJSON([]byte(jsonNumber(v)))
	return o
}

func jsonNumber(v float64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// ---- P1-2: value presence and explicit-null clearing ----

func TestRecordPointRequiresValueButAcceptsZero(t *testing.T) {
	_, store, _, _ := newTestStore(t)
	if _, err := store.saveMetrics(t.Context(), metricsSaveInput{
		DirectionID: "dir-legacy", Enabled: boolPtr(true),
		Metrics: &[]metricPatch{{ID: "m1", Title: strPtr("Score")}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.recordPoint(t.Context(), metricRecordInput{
		DirectionID: "dir-legacy", MetricID: "m1", ID: "missing",
	}); err == nil || !strings.Contains(err.Error(), okrCodeInvalidArgument) {
		t.Fatalf("missing value err = %v", err)
	}
	if _, err := store.recordPoint(t.Context(), metricRecordInput{
		DirectionID: "dir-legacy", MetricID: "m1", ID: "null", Value: nil,
	}); err == nil || !strings.Contains(err.Error(), okrCodeInvalidArgument) {
		t.Fatalf("null value err = %v", err)
	}
	res, err := store.recordPoint(t.Context(), metricRecordInput{
		DirectionID: "dir-legacy", MetricID: "m1", ID: "zero", Value: okrFloatPtr(0),
	})
	if err != nil {
		t.Fatalf("zero value must be accepted: %v", err)
	}
	if res.Revision != 2 {
		t.Fatalf("revision = %d", res.Revision)
	}
}

func TestExplicitNullClearsNullableFieldsViaTool(t *testing.T) {
	_, store, _, _ := newTestStore(t)
	okrTool := mustFindTool(t, store, "workspace_okr_save")
	_, err := okrTool.Run(t.Context(), modapi.ToolCall{Args: modapi.ToolArgs(
		`{"direction_id":"dir-legacy","enabled":true,"objective":"O","key_results":[{"id":"k1","title":"K","scale":"1-5","status":"met"}]}`)})
	if err != nil {
		t.Fatal(err)
	}
	_, err = okrTool.Run(t.Context(), modapi.ToolCall{Args: modapi.ToolArgs(
		`{"direction_id":"dir-legacy","key_results":[{"id":"k1","scale":null,"status":null}]}`)})
	if err != nil {
		t.Fatal(err)
	}
	okr, _, _ := store.loadOKR(t.Context(), "dir-legacy")
	if kr := okr.KeyResults[0]; kr.Scale != "" || kr.Status != "" {
		t.Fatalf("scale/status not cleared: %+v", kr)
	}

	metricsTool := mustFindTool(t, store, "workspace_metrics_save")
	_, err = metricsTool.Run(t.Context(), modapi.ToolCall{Args: modapi.ToolArgs(
		`{"direction_id":"dir-legacy","enabled":true,"metrics":[{"id":"m1","title":"M","baseline":1,"target":2}],"table":{"columns":["a"],"rows":[["x"]]}}`)})
	if err != nil {
		t.Fatal(err)
	}
	_, err = metricsTool.Run(t.Context(), modapi.ToolCall{Args: modapi.ToolArgs(
		`{"direction_id":"dir-legacy","metrics":[{"id":"m1","baseline":null,"target":null}],"table":null}`)})
	if err != nil {
		t.Fatal(err)
	}
	metrics, _, _ := store.loadMetrics(t.Context(), "dir-legacy")
	m := metrics.Metrics[0]
	if m.Baseline != nil || m.Target != nil || metrics.Table != nil {
		t.Fatalf("nulls did not clear fields: %+v table=%+v", m, metrics.Table)
	}
}

func TestOmittedNullableFieldsAreKept(t *testing.T) {
	_, store, _, _ := newTestStore(t)
	metricsTool := mustFindTool(t, store, "workspace_metrics_save")
	_, err := metricsTool.Run(t.Context(), modapi.ToolCall{Args: modapi.ToolArgs(
		`{"direction_id":"dir-legacy","enabled":true,"metrics":[{"id":"m1","title":"M","baseline":3}]}`)})
	if err != nil {
		t.Fatal(err)
	}
	_, err = metricsTool.Run(t.Context(), modapi.ToolCall{Args: modapi.ToolArgs(
		`{"direction_id":"dir-legacy","metrics":[{"id":"m1","title":"M2"}]}`)})
	if err != nil {
		t.Fatal(err)
	}
	metrics, _, _ := store.loadMetrics(t.Context(), "dir-legacy")
	if metrics.Metrics[0].Baseline == nil || *metrics.Metrics[0].Baseline != 3 {
		t.Fatalf("omitted baseline must be kept: %+v", metrics.Metrics[0])
	}
}

// ---- P1-3: pointer time alone selects the winner ----

func TestLegacyWinnerUsesPointerTimeNotSnapshot(t *testing.T) {
	records, store, _, _ := newTestStore(t)
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	// Tenure old: older pointer, but a newer snapshot update.
	seedPointerCycle(t, records, "dir-legacy", "tenure-old", "cycle-old", base, base.Add(20*time.Hour), true)
	// Tenure new: newer pointer, older snapshot.
	seedPointerCycle(t, records, "dir-legacy", "tenure-new", "cycle-new", base.Add(10*time.Hour), base.Add(1*time.Hour), true)

	receipt, err := store.ensureLegacyImport(t.Context(), "dir-legacy")
	if err != nil {
		t.Fatal(err)
	}
	if receipt.SourceTenureID != "tenure-new" {
		t.Fatalf("winner = %q, want tenure-new (latest pointer time)", receipt.SourceTenureID)
	}
}

func seedPointerCycle(t *testing.T, records *commitCountRecords, dir, tenure, cycle string, pointerAt, snapshotAt time.Time, visible bool) {
	t.Helper()
	cycleSnap := okrwire.CycleSnapshot{
		Cycle: okrwire.Cycle{ID: okrwire.CycleID(cycle), Title: "t", Objective: "o",
			Phase: okrwire.CyclePhaseTracking, Status: okrwire.CycleStatusActive,
			PeriodStart: pointerAt, PeriodEnd: pointerAt.Add(time.Hour)},
		Revision: 99, UpdatedAt: snapshotAt,
	}
	pointer := okrActivePointer{
		DirectionID: okrwire.DirectionID(dir), TenureID: okrwire.TenureID(tenure),
		CycleID: okrwire.CycleID(cycle), UpdatedAt: pointerAt,
	}
	controls := okrwire.ControlsState{
		DirectionID: okrwire.DirectionID(dir), TenureID: okrwire.TenureID(tenure),
		Controls: okrwire.Controls{UIVisible: visible, TargetAccepted: visible},
	}
	ops := []modapi.RecordOperation{
		seedOpWithData(okrStateCollection, okrActiveKey(dir, tenure), okrActivePrefix(dir), mustMarshal(t, pointer)),
		seedOpWithData(okrStateCollection, okrCycleKey(dir, tenure, cycle), okrDirectionCyclePrefix(dir), mustMarshal(t, cycleSnap)),
		seedOpWithData(okrStateCollection, okrControlsKey(dir, tenure), okrControlsPrefix(dir), mustMarshal(t, controls)),
	}
	if _, err := records.Commit(context.Background(), modapi.RecordCommitRequest{Ops: ops}); err != nil {
		t.Fatal(err)
	}
}

// ---- P1-4: retired series and environment changes stay separate ----

func TestLegacyRetiredSeriesAndEnvSplit(t *testing.T) {
	records, store, _, _ := newTestStore(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	start := now.Add(-time.Hour)
	cycle := okrwire.CycleSnapshot{
		Cycle: okrwire.Cycle{ID: "c1", Title: "w", Objective: "o", Phase: okrwire.CyclePhaseTracking,
			Status: okrwire.CycleStatusActive, PeriodStart: start, PeriodEnd: start.Add(time.Hour)},
		Metrics: []okrwire.MetricSpec{{ID: "m1", Title: "M", Direction: okrwire.HigherIsBetter, DefinitionVersion: "v"}},
		Series:  []okrwire.MetricSeries{{ID: "s1", MetricID: "m1", EnvFingerprint: "env-a", Role: okrwire.SeriesPrimary}},
	}
	pointer := okrActivePointer{DirectionID: "dir-legacy", TenureID: "tenure-legacy", CycleID: "c1", UpdatedAt: now}
	controls := okrwire.ControlsState{DirectionID: "dir-legacy", TenureID: "tenure-legacy",
		Controls: okrwire.Controls{UIVisible: true, TargetAccepted: true}}
	obs := []okrwire.Observation{
		{ID: "o-a", SeriesID: "s1", Value: 1, MeasuredAt: now, EnvFingerprint: "env-a"},
		{ID: "o-b", SeriesID: "s1", Value: 2, MeasuredAt: now, EnvFingerprint: "env-b"},
		{ID: "o-retired", SeriesID: "gone-series", Value: 3, MeasuredAt: now},
	}
	ops := []modapi.RecordOperation{
		seedOpWithData(okrStateCollection, okrActiveKey("dir-legacy", "tenure-legacy"), okrActivePrefix("dir-legacy"), mustMarshal(t, pointer)),
		seedOpWithData(okrStateCollection, okrCycleKey("dir-legacy", "tenure-legacy", "c1"), okrDirectionCyclePrefix("dir-legacy"), mustMarshal(t, cycle)),
		seedOpWithData(okrStateCollection, okrControlsKey("dir-legacy", "tenure-legacy"), okrControlsPrefix("dir-legacy"), mustMarshal(t, controls)),
	}
	for _, o := range obs {
		ops = append(ops, seedOpWithData(okrObservationCollection, string(o.ID),
			okrObservationPrefix("dir-legacy", "tenure-legacy", "c1"), mustMarshal(t, o)))
	}
	if _, err := records.Commit(context.Background(), modapi.RecordCommitRequest{Ops: ops}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ensureLegacyImport(t.Context(), "dir-legacy"); err != nil {
		t.Fatalf("retired series must not block import: %v", err)
	}
	metrics, _, _ := store.loadMetrics(t.Context(), "dir-legacy")
	if metrics == nil || len(metrics.Metrics) != 3 {
		t.Fatalf("want primary + env-b + retired metric, got %+v", metrics)
	}
	ids := map[string]bool{}
	for _, m := range metrics.Metrics {
		ids[m.ID] = true
	}
	if !ids["m1"] {
		t.Fatalf("primary metric id missing: %+v", metrics.Metrics)
	}
}

// ---- P1-5: long multibyte legacy ids are bounded and shared by KR and note ----

func TestLegacyLongKRIDBoundedAndUsable(t *testing.T) {
	records, store, _, _ := newTestStore(t)
	longID := strings.Repeat("汉", 43) // 129 UTF-8 bytes
	seedPointerCycle(t, records, "dir-legacy", "tenure-legacy", "cycle-long", time.Now(), time.Now(), true)
	// Replace the cycle record with one carrying the long KR id.
	now := time.Now().UTC()
	cycle := okrwire.CycleSnapshot{
		Cycle: okrwire.Cycle{ID: "cycle-long", Title: "w", Objective: "o", Phase: okrwire.CyclePhaseTracking,
			Status: okrwire.CycleStatusActive, PeriodStart: now.Add(-time.Hour), PeriodEnd: now},
		KeyResults: []okrwire.CycleKeyResult{{ID: okrwire.CycleKeyResultID(longID), Title: "T", Status: okrwire.KeyResultMet, Acceptance: "a", Reason: "r"}},
	}
	existing, _ := store.get(t.Context(), okrStateCollection, okrCycleKey("dir-legacy", "tenure-legacy", "cycle-long"))
	if _, err := records.Commit(context.Background(), modapi.RecordCommitRequest{Ops: []modapi.RecordOperation{{
		Op: modapi.RecordOpPut, Collection: okrStateCollection,
		Key: okrKey(okrCycleKey("dir-legacy", "tenure-legacy", "cycle-long")), Expected: expectedRevision(existing),
		SortKey: []byte(okrCycleKey("dir-legacy", "tenure-legacy", "cycle-long")), Data: mustMarshal(t, cycle),
	}}}); err != nil {
		t.Fatal(err)
	}
	receipt, err := store.ensureLegacyImport(t.Context(), "dir-legacy")
	if err != nil {
		t.Fatal(err)
	}
	_ = receipt
	okr, _, _ := store.loadOKR(t.Context(), "dir-legacy")
	if len(okr.KeyResults) != 1 {
		t.Fatalf("KR missing: %+v", okr.KeyResults)
	}
	mapped := okr.KeyResults[0].ID
	if len(mapped) > okrIDMaxBytes {
		t.Fatalf("mapped id %d bytes > 128", len(mapped))
	}
	notes, _, _, err := store.scanNotesPage(t.Context(), "dir-legacy", mapped, 10, "")
	if err != nil || len(notes) != 1 || notes[0].KRID != mapped {
		t.Fatalf("note must share mapped KR id: %+v err=%v", notes, err)
	}
	// The mapped id remains usable for new writes.
	if _, err := store.appendNote(t.Context(), okrNoteInput{
		DirectionID: "dir-legacy", KRID: mapped, ID: "new-note", Text: "ok",
	}); err != nil {
		t.Fatalf("append note to mapped KR: %v", err)
	}
}

func TestLegacyObservationMissingValueRejectsWholeDirection(t *testing.T) {
	records, store, _, _ := newTestStore(t)
	seedEligibleLegacy(t, records, "dir-legacy", "tenure-legacy", "cycle-legacy")
	bad := map[string]any{"id": "bad-obs", "series_id": "primary", "measured_at": "2026-12-21T12:00:00Z"}
	existing, _ := store.get(t.Context(), okrObservationCollection, "obs-1")
	_ = existing
	op := seedOpWithData(okrObservationCollection, "bad-obs",
		okrObservationPrefix("dir-legacy", "tenure-legacy", "cycle-legacy"), mustMarshal(t, bad))
	if _, err := records.Commit(context.Background(), modapi.RecordCommitRequest{Ops: []modapi.RecordOperation{op}}); err != nil {
		t.Fatal(err)
	}
	_, err := store.ensureLegacyImport(t.Context(), "dir-legacy")
	if err == nil || !strings.Contains(err.Error(), okrCodeUnavailable) {
		t.Fatalf("missing value err = %v", err)
	}
	if receipt, _ := store.get(t.Context(), directionOKRCollection, okrImportKey("dir-legacy")); receipt != nil {
		t.Fatal("no receipt may be committed on corrupt observation")
	}
}

// ---- P1-8: timed point sorts before order-only points ----

func TestMixedOrderTimedPointFirstInPage(t *testing.T) {
	records, store, _, _ := newTestStore(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	start := now.Add(-time.Hour)
	cycle := okrwire.CycleSnapshot{
		Cycle: okrwire.Cycle{ID: "c1", Title: "w", Objective: "o", Phase: okrwire.CyclePhaseTracking,
			Status: okrwire.CycleStatusActive, PeriodStart: start, PeriodEnd: now},
		Metrics: []okrwire.MetricSpec{{ID: "m1", Title: "M", Direction: okrwire.HigherIsBetter, DefinitionVersion: "v"}},
		Series:  []okrwire.MetricSeries{{ID: "s1", MetricID: "m1", EnvFingerprint: "e", Role: okrwire.SeriesPrimary}},
	}
	pointer := okrActivePointer{DirectionID: "dir-legacy", TenureID: "tenure-legacy", CycleID: "c1", UpdatedAt: now}
	controls := okrwire.ControlsState{DirectionID: "dir-legacy", TenureID: "tenure-legacy",
		Controls: okrwire.Controls{UIVisible: true, TargetAccepted: true}}
	ops := []modapi.RecordOperation{
		seedOpWithData(okrStateCollection, okrActiveKey("dir-legacy", "tenure-legacy"), okrActivePrefix("dir-legacy"), mustMarshal(t, pointer)),
		seedOpWithData(okrStateCollection, okrCycleKey("dir-legacy", "tenure-legacy", "c1"), okrDirectionCyclePrefix("dir-legacy"), mustMarshal(t, cycle)),
		seedOpWithData(okrStateCollection, okrControlsKey("dir-legacy", "tenure-legacy"), okrControlsPrefix("dir-legacy"), mustMarshal(t, controls)),
	}
	for i := uint64(1); i <= 35; i++ {
		o := okrwire.Observation{ID: okrwire.ObservationID("ord-" + padID(int(i))), SeriesID: "s1", Value: float64(i), MainlineOrder: &i}
		ops = append(ops, seedOpWithData(okrObservationCollection, string(o.ID),
			okrObservationPrefix("dir-legacy", "tenure-legacy", "c1"), mustMarshal(t, o)))
	}
	timed := okrwire.Observation{ID: "timed", SeriesID: "s1", Value: 99, MeasuredAt: now}
	ops = append(ops, seedOpWithData(okrObservationCollection, "timed",
		okrObservationPrefix("dir-legacy", "tenure-legacy", "c1"), mustMarshal(t, timed)))
	if _, err := records.Commit(context.Background(), modapi.RecordCommitRequest{Ops: ops}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ensureLegacyImport(t.Context(), "dir-legacy"); err != nil {
		t.Fatal(err)
	}
	pageAny, err := store.getOKR(t.Context(), okrGetInput{DirectionID: "dir-legacy", MetricID: "m1", Limit: 30})
	if err != nil {
		t.Fatal(err)
	}
	page := pageAny.(okrPage[metricPoint])
	if len(page.Items) != 30 || page.Items[0].At == nil || page.Items[0].ID != "timed" {
		t.Fatalf("timed point must be first: %+v", page.Items[:min(3, len(page.Items))])
	}
}

// ---- P2-11: retry with original revision replays ----

func TestAppendReplayBeforeRevisionCheck(t *testing.T) {
	_, store, _, _ := newTestStore(t)
	newSeededOKR(t, store)
	first, err := store.appendNote(t.Context(), okrNoteInput{
		DirectionID: "dir-legacy", KRID: "kr1", ID: "n1", Text: "x",
	})
	if err != nil || first.Revision != 2 {
		t.Fatalf("first append: %+v %v", first, err)
	}
	retry, err := store.appendNote(t.Context(), okrNoteInput{
		DirectionID: "dir-legacy", KRID: "kr1", ID: "n1", Text: "x", Revision: okrUint64Ptr(1),
	})
	if err != nil {
		t.Fatalf("retry with stale revision should replay: %v", err)
	}
	if !retry.Replayed || retry.Revision != 2 {
		t.Fatalf("retry result = %+v", retry)
	}
}

func okrUint64Ptr(v uint64) *uint64 { return &v }
