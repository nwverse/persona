package taskworkspace

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

// seedLegacyEdgeCycle writes an active, visible, accepted legacy cycle with the given snapshot and observations.
// It resets the commit counter so tests can count import commits.
func seedLegacyEdgeCycle(t *testing.T, records *commitCountRecords, dir, tenure, cycleID string,
	snapshot okrwire.CycleSnapshot, observations ...okrwire.Observation) {
	t.Helper()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	snapshot.Cycle.ID = okrwire.CycleID(cycleID)
	if snapshot.Cycle.Status == "" {
		snapshot.Cycle.Status = okrwire.CycleStatusActive
	}
	if snapshot.UpdatedAt.IsZero() {
		snapshot.UpdatedAt = now
	}
	pointer := okrActivePointer{
		DirectionID: okrwire.DirectionID(dir), TenureID: okrwire.TenureID(tenure),
		CycleID: okrwire.CycleID(cycleID), UpdatedAt: now,
	}
	controls := okrwire.ControlsState{
		DirectionID: okrwire.DirectionID(dir), TenureID: okrwire.TenureID(tenure),
		Controls: okrwire.Controls{UIVisible: true, TargetAccepted: true},
	}
	ops := []modapi.RecordOperation{
		seedOpWithData(okrStateCollection, okrActiveKey(modapi.WorkspaceDirectionKey(dir), tenure), okrActivePrefix(modapi.WorkspaceDirectionKey(dir)), mustMarshal(t, pointer)),
		seedOpWithData(okrStateCollection, okrCycleKey(modapi.WorkspaceDirectionKey(dir), tenure, cycleID), okrDirectionCyclePrefix(modapi.WorkspaceDirectionKey(dir)), mustMarshal(t, snapshot)),
		seedOpWithData(okrStateCollection, okrControlsKey(modapi.WorkspaceDirectionKey(dir), tenure), okrControlsPrefix(modapi.WorkspaceDirectionKey(dir)), mustMarshal(t, controls)),
	}
	for _, observation := range observations {
		ops = append(ops, seedOpWithData(okrObservationCollection, string(observation.ID),
			okrObservationPrefix(modapi.WorkspaceDirectionKey(dir), tenure, cycleID), mustMarshal(t, observation)))
	}
	if _, err := records.Commit(context.Background(), modapi.RecordCommitRequest{Ops: ops}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	records.commits.Store(0)
}

func legacyEdgeSpec(id, title, unit string, baseline, target float64) okrwire.MetricSpec {
	return okrwire.MetricSpec{
		ID: okrwire.MetricID(id), DirectionID: "dir-legacy", Title: title, Unit: unit,
		Direction: okrwire.HigherIsBetter, Baseline: okrFloatPtr(baseline), Target: okrFloatPtr(target),
		DefinitionVersion: "v1",
	}
}

func metricByID(metrics *directionMetrics, id string) (metric, bool) {
	for _, m := range metrics.Metrics {
		if m.ID == id {
			return m, true
		}
	}
	return metric{}, false
}

// TestLegacyMetricDefinitionsSurviveWithoutReadings covers definitions-only metrics, partially observed metrics and
// metadata inheritance for control and environment-replaced groups.
func TestLegacyMetricDefinitionsSurviveWithoutReadings(t *testing.T) {
	records, store, _, _ := newTestStore(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	snapshot := okrwire.CycleSnapshot{
		Cycle: okrwire.Cycle{
			ID: "cycle-edge", Title: "w", Objective: "o",
			Phase: okrwire.CyclePhaseTracking, Status: okrwire.CycleStatusActive,
			PeriodStart: now.Add(-time.Hour), PeriodEnd: now,
		},
		// "m-idle" is defined twice on purpose; the import must keep one stable definition.
		Metrics: []okrwire.MetricSpec{
			legacyEdgeSpec("m-observed", "Observed", "ms", 100, 80),
			legacyEdgeSpec("m-control", "Control", "%", 10, 0),
			legacyEdgeSpec("m-idle", "Idle", "days", 5, 1),
			legacyEdgeSpec("m-idle", "Idle duplicate", "days", 5, 1),
		},
		Series: []okrwire.MetricSeries{
			{ID: "s-primary", MetricID: "m-observed", EnvFingerprint: "env-a", Role: okrwire.SeriesPrimary},
			{ID: "s-control-primary", MetricID: "m-control", EnvFingerprint: "env-c0", Role: okrwire.SeriesPrimary},
			{ID: "s-control", MetricID: "m-control", EnvFingerprint: "env-c", Role: okrwire.SeriesControl},
		},
		UpdatedAt: now,
	}
	observations := []okrwire.Observation{
		{ID: "obs-primary", SeriesID: "s-primary", Value: 90, MeasuredAt: now, EnvFingerprint: "env-a"},
		// The primary series reports from another environment: its group is secondary but must keep spec metadata.
		{ID: "obs-env", SeriesID: "s-primary", Value: 91, MeasuredAt: now.Add(time.Minute), EnvFingerprint: "env-b"},
		// A control-series reading creates the control group without covering the canonical primary definition.
		{ID: "obs-control", SeriesID: "s-control", Value: 110, MeasuredAt: now.Add(2 * time.Minute), EnvFingerprint: "env-c"},
	}
	seedLegacyEdgeCycle(t, records, "dir-legacy", "tenure-legacy", "cycle-edge", snapshot, observations...)

	receipt, err := store.ensureLegacyImport(t.Context(), legacyDir)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if !receipt.ImportedMetrics {
		t.Fatalf("definitions-only metrics must be imported: %+v", receipt)
	}
	metrics, _, err := store.loadMetrics(t.Context(), "dir-legacy")
	if err != nil || metrics == nil {
		t.Fatalf("metrics record missing: %v", err)
	}

	wantIDs := map[string]bool{"m-observed": true, "m-control": true, "m-idle": true}
	if len(metrics.Metrics) != 5 {
		t.Fatalf("metrics = %+v, want primary, env group, control group, control def, idle def", metrics.Metrics)
	}
	for _, m := range metrics.Metrics {
		if strings.HasPrefix(m.ID, "legacy-") {
			// Secondary groups are titled after the environment and inherit the spec metadata.
			if m.Unit != "ms" && m.Unit != "%" {
				t.Fatalf("secondary group %+v lost its unit", m)
			}
			continue
		}
		wantIDs[m.ID] = false
	}
	for id, missing := range wantIDs {
		if missing {
			t.Fatalf("canonical definition %q missing from %+v", id, metrics.Metrics)
		}
	}

	observed, ok := metricByID(metrics, "m-observed")
	if !ok || observed.Unit != "ms" || observed.Baseline == nil || *observed.Baseline != 100 ||
		observed.Target == nil || *observed.Target != 80 {
		t.Fatalf("primary definition metadata wrong: %+v", observed)
	}
	control, ok := metricByID(metrics, "m-control")
	if !ok || control.Unit != "%" || control.Baseline == nil || *control.Baseline != 10 ||
		control.Target == nil || *control.Target != 0 {
		t.Fatalf("unobserved control metric definition must keep metadata: %+v", control)
	}
	idle, ok := metricByID(metrics, "m-idle")
	if !ok || idle.Unit != "days" || idle.Baseline == nil || *idle.Baseline != 5 ||
		idle.Target == nil || *idle.Target != 1 {
		t.Fatalf("unobserved metric definition must keep metadata: %+v", idle)
	}
	// Snapshot order is stable for the definitions appended after observation groups.
	if metrics.Metrics[len(metrics.Metrics)-2].ID != "m-control" ||
		metrics.Metrics[len(metrics.Metrics)-1].ID != "m-idle" {
		t.Fatalf("unobserved definitions must follow spec order: %+v", metrics.Metrics)
	}

	// The canonical definitions without primary readings have zero points; the secondary groups carry theirs.
	for _, id := range []string{"m-control", "m-idle"} {
		points, _, _, err := store.scanPointsPage(t.Context(), "dir-legacy", id, 100, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(points) != 0 {
			t.Fatalf("metric %s must have no imported points, got %+v", id, points)
		}
	}
	controlGroup := 0
	for _, m := range metrics.Metrics {
		if strings.HasPrefix(m.ID, "legacy-") && m.Unit == "%" {
			controlGroup++
			if m.Baseline == nil || *m.Baseline != 10 || m.Target == nil || *m.Target != 0 {
				t.Fatalf("control group lost spec metadata: %+v", m)
			}
			points, _, _, err := store.scanPointsPage(t.Context(), "dir-legacy", m.ID, 100, "")
			if err != nil {
				t.Fatal(err)
			}
			if len(points) != 1 || points[0].Value != 110 {
				t.Fatalf("control group points = %+v", points)
			}
		}
	}
	if controlGroup != 1 {
		t.Fatalf("want exactly one control secondary group, got %d", controlGroup)
	}
	envGroup := 0
	for _, m := range metrics.Metrics {
		if strings.HasPrefix(m.ID, "legacy-") && strings.Contains(m.Title, "env-b") {
			envGroup++
			if m.Unit != "ms" || m.Baseline == nil || *m.Baseline != 100 ||
				m.Target == nil || *m.Target != 80 {
				t.Fatalf("environment-replaced group lost spec metadata: %+v", m)
			}
		}
	}
	if envGroup != 1 {
		t.Fatalf("want exactly one environment secondary group, got %d", envGroup)
	}

	// Idempotent re-read: the receipt gates the second access and the record is unchanged.
	before := mustMarshal(t, metrics)
	again, err := store.ensureLegacyImport(t.Context(), legacyDir)
	if err != nil || again.SourceDigest != receipt.SourceDigest {
		t.Fatalf("second ensure: %+v %v", again, err)
	}
	if records.commitCount() != 1 {
		t.Fatalf("import commits = %d, want 1", records.commitCount())
	}
	metrics2, _, err := store.loadMetrics(t.Context(), "dir-legacy")
	if err != nil || string(mustMarshal(t, metrics2)) != string(before) {
		t.Fatalf("metrics changed after re-read: %+v %v", metrics2, err)
	}
}

// TestLegacyImportWithoutDefinitionsOrReadingsCreatesNoMetrics preserves the nil direction_metrics semantics.
func TestLegacyImportWithoutDefinitionsOrReadingsCreatesNoMetrics(t *testing.T) {
	records, store, _, _ := newTestStore(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	snapshot := okrwire.CycleSnapshot{
		Cycle: okrwire.Cycle{
			ID: "cycle-empty", Title: "w", Objective: "o",
			Phase: okrwire.CyclePhaseTracking, Status: okrwire.CycleStatusActive,
			PeriodStart: now.Add(-time.Hour), PeriodEnd: now,
		},
		// An empty-id spec is not a usable definition and must not produce a metric.
		Metrics: []okrwire.MetricSpec{{ID: "", Title: "ignored"}},
	}
	seedLegacyEdgeCycle(t, records, "dir-legacy", "tenure-legacy", "cycle-empty", snapshot)

	receipt, err := store.ensureLegacyImport(t.Context(), legacyDir)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if receipt.ImportedMetrics {
		t.Fatalf("no metrics may be imported without definitions or readings: %+v", receipt)
	}
	if record, _ := store.get(t.Context(), directionMetricsCollection, metricsMainKey("dir-legacy")); record != nil {
		t.Fatalf("direction_metrics record must be absent, got %+v", record)
	}
	if okr, _, err := store.loadOKR(t.Context(), "dir-legacy"); err != nil || okr == nil {
		t.Fatalf("OKR record must still import: %v %+v", err, okr)
	}
}

// TestLegacyMetricDefinitionCountStaysBelowTheCap covers the cap once definitions without readings are appended.
func TestLegacyMetricDefinitionCountStaysBelowTheCap(t *testing.T) {
	records, store, _, _ := newTestStore(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	snapshot := okrwire.CycleSnapshot{
		Cycle: okrwire.Cycle{
			ID: "cycle-many", Title: "w", Objective: "o",
			Phase: okrwire.CyclePhaseTracking, Status: okrwire.CycleStatusActive,
			PeriodStart: now.Add(-time.Hour), PeriodEnd: now,
		},
		UpdatedAt: now,
	}
	for i := 0; i < metricsMaxCount+1; i++ {
		snapshot.Metrics = append(snapshot.Metrics, legacyEdgeSpec(
			"m"+padID(i), "M", "", 0, 1))
	}
	seedLegacyEdgeCycle(t, records, "dir-legacy", "tenure-legacy", "cycle-many", snapshot)

	_, err := store.ensureLegacyImport(t.Context(), legacyDir)
	wantOKRCode(t, err, okrCodeTooLarge)
	if records.commitCount() != 0 {
		t.Fatalf("oversized definition set must not commit, commits=%d", records.commitCount())
	}
	if record, _ := store.get(t.Context(), directionMetricsCollection, metricsMainKey("dir-legacy")); record != nil {
		t.Fatal("failed import left a metrics record")
	}
}

// TestLegacyOversizedKRTextSplitsIntoOrderedNotes builds the largest legal legacy KR content and verifies that the
// merged text is split into deterministic, size-bounded, ordered shards that survive re-read.
func TestLegacyOversizedKRTextSplitsIntoOrderedNotes(t *testing.T) {
	records, store, _, _ := newTestStore(t)
	now := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)
	// 2000 runes per long field, 200 runes per evidence title and a 2048-byte URL per link: the old contract ceiling.
	longField := strings.Repeat("\u4e2d", 2000)
	longTitle := strings.Repeat("\u8bc1", 200)
	urlPrefix := "https://example.test/evidence?u="
	longURL := urlPrefix + strings.Repeat("a", 2048-len(urlPrefix))
	kr := okrwire.CycleKeyResult{
		ID: "kr-big", Title: "Big KR", Status: okrwire.KeyResultMet,
		Reason: longField, Gap: longField, Next: longField,
		VerifiedAt: now,
	}
	for i := 0; i < 10; i++ {
		kr.Evidence = append(kr.Evidence, okrwire.KeyResultEvidenceLink{Title: longTitle, URL: longURL})
	}
	merged := mergeLegacyKRText(kr)
	if len(merged) <= okrNoteMaxBytes {
		t.Fatalf("test fixture must exceed %d bytes, got %d", okrNoteMaxBytes, len(merged))
	}

	snapshot := okrwire.CycleSnapshot{
		Cycle: okrwire.Cycle{
			ID: "cycle-big", Title: "w", Objective: "o",
			Phase: okrwire.CyclePhaseTracking, Status: okrwire.CycleStatusActive,
			PeriodStart: now.Add(-time.Hour), PeriodEnd: now,
		},
		KeyResults: []okrwire.CycleKeyResult{kr},
		UpdatedAt:  now.Add(2 * time.Hour),
	}
	seedLegacyEdgeCycle(t, records, "dir-legacy", "tenure-legacy", "cycle-big", snapshot)

	receipt, err := store.ensureLegacyImport(t.Context(), legacyDir)
	if err != nil {
		t.Fatalf("oversized KR must import: %v", err)
	}
	if records.commitCount() != 1 {
		t.Fatalf("import commits = %d, want 1", records.commitCount())
	}

	notes, _, _, err := store.scanNotesPage(t.Context(), "dir-legacy", "kr-big", 100, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) < 2 {
		t.Fatalf("expected at least 2 shards, got %d: %+v", len(notes), notes)
	}

	baseID := "legacy-" + okrIDHash("dir-legacy\x00tenure-legacy\x00cycle-big\x00kr-big")
	wantIDs := make([]string, len(notes))
	for i := range notes {
		if i == 0 {
			wantIDs[i] = baseID
		} else {
			wantIDs[i] = baseID + "-p" + strconv.Itoa(i+1)
		}
	}
	joined := strings.Builder{}
	for i, note := range notes {
		if note.ID != wantIDs[i] {
			t.Fatalf("shard %d id = %q, want %q (all ids: %v)", i, note.ID, wantIDs[i], noteIDs(notes))
		}
		if len(note.ID) > 128 {
			t.Fatalf("note id %d bytes exceeds 128: %q", len(note.ID), note.ID)
		}
		// The stored record bytes are exactly what the batch size guard measured.
		stored, err := store.get(t.Context(), directionOKRCollection, okrNoteKey("dir-legacy", "kr-big", note.ID))
		if err != nil || stored == nil {
			t.Fatalf("stored shard %q missing: %v", note.ID, err)
		}
		if len(stored.Data) > okrNoteMaxBytes {
			t.Fatalf("shard %d encoded record is %d bytes > %d", i, len(stored.Data), okrNoteMaxBytes)
		}
		if note.KRID != "kr-big" || note.DirectionID != "dir-legacy" {
			t.Fatalf("shard %d identity wrong: %+v", i, note)
		}
		if i > 0 && !note.At.Before(notes[i-1].At) {
			t.Fatalf("shard %d At %v must precede shard %d At %v for reading order", i, note.At, i-1, notes[i-1].At)
		}
		joined.WriteString(note.Text)
	}
	if joined.String() != merged {
		t.Fatalf("shard text must concatenate to the merged text byte-for-byte\nwant len %d got %d",
			len(merged), joined.Len())
	}

	// The mapper is deterministic: rebuilding notes yields the same ids, text and timestamps.
	winner, _, err := store.selectLegacySource(t.Context(), legacyDir)
	if err != nil {
		t.Fatal(err)
	}
	rebuiltSnapshot, _, err := store.cycleSnapshot(t.Context(), "dir-legacy", winner.tenure, winner.cycleID)
	if err != nil {
		t.Fatal(err)
	}
	rebuilt, err := store.mapLegacyKRNotes(t.Context(), "dir-legacy", winner, rebuiltSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	if len(rebuilt) != len(notes) {
		t.Fatalf("rebuilt %d shards, stored %d", len(rebuilt), len(notes))
	}
	for i := range rebuilt {
		if rebuilt[i].ID != notes[i].ID || rebuilt[i].Text != notes[i].Text || !rebuilt[i].At.Equal(notes[i].At) {
			t.Fatalf("shard %d not deterministic: rebuilt=%+v stored=%+v", i, rebuilt[i], notes[i])
		}
	}

	// A second access is idempotent: the receipt prevents another import and no shards are duplicated.
	if again, err := store.ensureLegacyImport(t.Context(), legacyDir); err != nil ||
		again.SourceDigest != receipt.SourceDigest {
		t.Fatalf("second ensure: %+v %v", again, err)
	}
	if records.commitCount() != 1 {
		t.Fatalf("second import committed %d batches", records.commitCount())
	}
	notesAgain, _, _, err := store.scanNotesPage(t.Context(), "dir-legacy", "kr-big", 100, "")
	if err != nil || len(notesAgain) != len(notes) {
		t.Fatalf("re-read notes = %d err=%v", len(notesAgain), err)
	}
}

// TestSplitLegacyKRNoteHardWrapsSingleLine verifies the rune-boundary fallback when one line alone is over budget.
func TestSplitLegacyKRNoteHardWrapsSingleLine(t *testing.T) {
	base := progressNote{
		ID: "legacy-hash", DirectionID: "d", KRID: "k",
		At:   time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC),
		Text: strings.Repeat("\u4e2d", 20000),
	}
	shards := splitLegacyKRNote(base)
	if len(shards) < 2 {
		t.Fatalf("expected multiple shards, got %d", len(shards))
	}
	joined := ""
	for i, shard := range shards {
		data := mustMarshal(t, shard)
		if len(data) > okrNoteMaxBytes {
			t.Fatalf("shard %d is %d bytes > %d", i, len(data), okrNoteMaxBytes)
		}
		if !utf8.ValidString(shard.Text) {
			t.Fatalf("shard %d cut at an invalid UTF-8 boundary", i)
		}
		if i == 0 {
			if shard.ID != base.ID {
				t.Fatalf("first shard id = %q", shard.ID)
			}
		} else if shard.ID != "legacy-hash-p"+strconv.Itoa(i+1) {
			t.Fatalf("shard %d id = %q", i, shard.ID)
		}
		joined += shard.Text
	}
	if joined != base.Text {
		t.Fatal("shards did not preserve the text exactly")
	}
}

func noteIDs(notes []progressNote) []string {
	ids := make([]string, len(notes))
	for i := range notes {
		ids[i] = notes[i].ID
	}
	return ids
}
