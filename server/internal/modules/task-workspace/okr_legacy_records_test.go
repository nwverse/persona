package taskworkspace

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

type commitCountRecords struct {
	*memoryRecords
	commits atomic.Int64
}

func (c *commitCountRecords) Commit(ctx context.Context, req modapi.RecordCommitRequest) (modapi.RecordCommitResult, error) {
	c.commits.Add(1)
	return c.memoryRecords.Commit(ctx, req)
}

func (c *commitCountRecords) commitCount() int64 { return c.commits.Load() }

type fakeLeadAuthority struct {
	tenure string
	err    error
	calls  int
	dir    modapi.WorkspaceDirectionID
}

func (l *fakeLeadAuthority) AuthorizeDirectionLead(_ context.Context, _ modapi.ToolCall, direction modapi.WorkspaceDirectionID) (modapi.WorkspaceDirection, error) {
	l.calls++
	l.dir = direction
	if l.err != nil {
		return modapi.WorkspaceDirection{}, l.err
	}
	return modapi.WorkspaceDirection{ID: direction, Key: modapi.WorkspaceDirectionKey(direction), TenureID: modapi.WorkspaceTenureID(l.tenure)}, nil
}

type fakeDirectionReader struct {
	dirs    map[string]modapi.WorkspaceDirection
	listed  []modapi.WorkspaceDirection
	listErr error
	err     error
}

var errTestNoDirection = errors.New("no such direction: GET /api/v1/assistant/leaders lists them")

func (f *fakeDirectionReader) Directions(_ context.Context) ([]modapi.WorkspaceDirection, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	if f.listed != nil {
		return keyed(f.listed...), nil
	}
	out := make([]modapi.WorkspaceDirection, 0, len(f.dirs))
	for _, view := range f.dirs {
		out = append(out, view)
	}
	return keyed(out...), nil
}

// keyed gives a direction that never changed hands the key such a one has: its id.
func keyed(views ...modapi.WorkspaceDirection) []modapi.WorkspaceDirection {
	for i := range views {
		views[i].Key = cmp.Or(views[i].Key, modapi.WorkspaceDirectionKey(views[i].ID))
	}
	return views
}

func (f *fakeDirectionReader) Direction(_ context.Context, id modapi.WorkspaceDirectionID) (modapi.WorkspaceDirection, error) {
	if f.err != nil {
		return modapi.WorkspaceDirection{}, f.err
	}
	if d, ok := f.dirs[string(id)]; ok {
		return keyed(d)[0], nil
	}
	return modapi.WorkspaceDirection{}, errTestNoDirection
}

// legacyDir is the direction newTestStore knows, never handed over: its key and id are spelled alike.
var legacyDir = okrDirection{key: "dir-legacy", id: "dir-legacy", tenure: "tenure-legacy"}

// dirNamed is another direction that was never handed over.
func dirNamed(id string) okrDirection {
	return okrDirection{key: modapi.WorkspaceDirectionKey(id), id: id}
}

func newTestStore(t *testing.T) (*commitCountRecords, *okrStore, *fakeDirectionReader, *fakeLeadAuthority) {
	t.Helper()
	records := &commitCountRecords{memoryRecords: newMemoryRecords()}
	store := newOKRStore(records)
	fixedNow := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return fixedNow }
	reader := &fakeDirectionReader{dirs: map[string]modapi.WorkspaceDirection{
		"dir-legacy": {ID: "dir-legacy", Key: "dir-legacy", TenureID: "tenure-legacy"},
	}}
	store.directions = reader
	lead := &fakeLeadAuthority{tenure: "tenure-legacy"}
	store.lead = lead
	return records, store, reader, lead
}

func seedOpWithData(collection, key string, sortPrefix, data []byte) modapi.RecordOperation {
	return modapi.RecordOperation{
		Op:         modapi.RecordOpPut,
		Collection: modapi.RecordCollection(collection),
		Key:        okrKey(key),
		Expected:   0,
		SortKey:    append(append([]byte(nil), sortPrefix...), []byte("seed")...),
		Data:       data,
	}
}

func mustMarshal(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func okrFloatPtr(v float64) *float64 { return &v }

// seedEligibleLegacy writes an active, visible, accepted legacy cycle with one KR, a primary series and a second
// control series, plus verified/suspect/invalid observations and one order-only reading.
func seedEligibleLegacy(t *testing.T, records *commitCountRecords, direction, tenure, cycleID string) {
	t.Helper()
	fixedNow := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	start := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	verifiedAt := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)
	cycle := okrwire.CycleSnapshot{
		Cycle: okrwire.Cycle{
			ID:          okrwire.CycleID(cycleID),
			Title:       "Legacy wave",
			Objective:   "Reduce latency",
			Phase:       okrwire.CyclePhaseTracking,
			Status:      okrwire.CycleStatusActive,
			PeriodStart: start,
			PeriodEnd:   start.Add(7 * 24 * time.Hour),
		},
		KeyResults: []okrwire.CycleKeyResult{{
			ID:             "kr-old",
			Title:          "Cut p95",
			Status:         okrwire.KeyResultMet,
			Acceptance:     "p95 below 100ms",
			Reason:         "We shipped the cache",
			Gap:            "none",
			Next:           "keep watching",
			Evidence:       []okrwire.KeyResultEvidenceLink{{Title: "PR", URL: "https://example.test/pr/1"}},
			VerifiedCommit: "abc123",
			VerifiedAt:     verifiedAt,
			MetricIDs:      []okrwire.MetricID{"latency"},
		}},
		Metrics: []okrwire.MetricSpec{{
			ID: "latency", DirectionID: okrwire.DirectionID(direction), Title: "P95 latency", Unit: "ms",
			Direction: okrwire.LowerIsBetter, Baseline: okrFloatPtr(100), Target: okrFloatPtr(80), DefinitionVersion: "v1",
		}},
		Series: []okrwire.MetricSeries{
			{ID: "primary", MetricID: "latency", EnvFingerprint: "linux-amd64", Role: okrwire.SeriesPrimary},
			{ID: "control", MetricID: "latency", EnvFingerprint: "linux-arm64", Role: okrwire.SeriesControl},
		},
		Revision:  3,
		UpdatedAt: fixedNow,
	}
	pointer := okrActivePointer{
		DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(tenure),
		CycleID: okrwire.CycleID(cycleID), UpdatedAt: fixedNow,
	}
	controls := okrwire.ControlsState{
		DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(tenure),
		Controls: okrwire.Controls{UIVisible: true, TargetAccepted: true, CollectionAuthorized: false},
		Revision: 1,
	}
	observations := []okrwire.Observation{
		{ID: "obs-1", SeriesID: "primary", Value: 90, MeasuredAt: fixedNow, Quality: okrwire.QualityVerified},
		{ID: "obs-2", SeriesID: "control", Value: 110, MeasuredAt: fixedNow.Add(time.Hour), Quality: okrwire.QualitySuspect},
		{ID: "obs-3", SeriesID: "primary", Value: 120, MeasuredAt: fixedNow.Add(2 * time.Hour), Quality: okrwire.QualityInvalid},
	}
	orderOnly := uint64(7)
	observations = append(observations, okrwire.Observation{
		ID: "obs-4", SeriesID: "primary", Value: 95, MainlineOrder: &orderOnly,
	})

	ops := []modapi.RecordOperation{
		seedOpWithData(okrStateCollection, okrActiveKey(modapi.WorkspaceDirectionKey(direction), tenure), okrActivePrefix(modapi.WorkspaceDirectionKey(direction)), mustMarshal(t, pointer)),
		seedOpWithData(okrStateCollection, okrCycleKey(modapi.WorkspaceDirectionKey(direction), tenure, cycleID), okrDirectionCyclePrefix(modapi.WorkspaceDirectionKey(direction)), mustMarshal(t, cycle)),
		seedOpWithData(okrStateCollection, okrControlsKey(modapi.WorkspaceDirectionKey(direction), tenure), okrControlsPrefix(modapi.WorkspaceDirectionKey(direction)), mustMarshal(t, controls)),
	}
	for _, obs := range observations {
		ops = append(ops, seedOpWithData(okrObservationCollection, string(obs.ID),
			okrObservationPrefix(modapi.WorkspaceDirectionKey(direction), tenure, cycleID), mustMarshal(t, obs)))
	}
	// Importable KR status evidence.
	evidence := legacyEvidence{
		ID: "kr-status-abcdef0123456789-r3", Reference: "kr-old", OccurredAt: fixedNow.Add(-time.Hour),
		Kind: "milestone", Title: "status changed",
	}
	ops = append(ops, seedOpWithData(okrEvidenceCollection, "e-key",
		okrEvidencePrefix(modapi.WorkspaceDirectionKey(direction), tenure, cycleID), mustMarshal(t, evidence)))
	if _, err := records.Commit(context.Background(), modapi.RecordCommitRequest{Ops: ops}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	records.commits.Store(0)
}

func TestLegacyImportMapsEligibleCycleOnce(t *testing.T) {
	records, store, _, _ := newTestStore(t)
	seedEligibleLegacy(t, records, "dir-legacy", "tenure-legacy", "cycle-legacy")

	receipt, err := store.ensureLegacyImport(t.Context(), legacyDir)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if !receipt.ImportedOKR || !receipt.ImportedMetrics || receipt.SourceTenureID != "tenure-legacy" ||
		receipt.SourceCycleID != "cycle-legacy" || receipt.SourceDigest == "" {
		t.Fatalf("receipt incomplete: %+v", receipt)
	}
	if records.commitCount() != 1 {
		t.Fatalf("import commits = %d, want 1", records.commitCount())
	}

	okr, _, err := store.loadOKR(t.Context(), "dir-legacy")
	if err != nil || okr == nil {
		t.Fatalf("okr missing: %v %+v", err, okr)
	}
	if !okr.Enabled || okr.Objective != "Reduce latency" || len(okr.KeyResults) != 1 {
		t.Fatalf("okr mapping: %+v", okr)
	}
	kr := okr.KeyResults[0]
	if kr.ID != "kr-old" || kr.Status != "met" || len(kr.Criteria) != 1 || kr.Criteria[0] != "p95 below 100ms" {
		t.Fatalf("KR mapping: %+v", kr)
	}
	if len(kr.LinkedTaskIDs) != 0 {
		t.Fatalf("linked_task_ids must be empty, got %+v", kr.LinkedTaskIDs)
	}

	notes, err := store.latestNotes(t.Context(), "dir-legacy", "kr-old", 10)
	if err != nil || len(notes) != 1 {
		t.Fatalf("notes = %v err=%v", notes, err)
	}
	if !strings.Contains(notes[0].Text, "We shipped the cache") || !strings.Contains(notes[0].Text, "https://example.test/pr/1") {
		t.Fatalf("merged note text: %q", notes[0].Text)
	}
	if !strings.HasPrefix(notes[0].ID, "legacy-") {
		t.Fatalf("legacy note id = %q", notes[0].ID)
	}

	metrics, _, err := store.loadMetrics(t.Context(), "dir-legacy")
	if err != nil || metrics == nil {
		t.Fatalf("metrics missing: %v", err)
	}
	if !metrics.Enabled || len(metrics.Metrics) != 2 {
		t.Fatalf("metrics = %+v", metrics.Metrics)
	}
	byID := map[string]metric{}
	for _, m := range metrics.Metrics {
		byID[m.ID] = m
	}
	if _, ok := byID["latency"]; !ok {
		t.Fatalf("primary series must keep metric id: %+v", metrics.Metrics)
	}
	var secondary *metric
	for i := range metrics.Metrics {
		if metrics.Metrics[i].ID != "latency" {
			secondary = &metrics.Metrics[i]
		}
	}
	if secondary == nil || !strings.Contains(secondary.Title, "P95 latency") || !strings.Contains(secondary.Title, "linux-arm64") {
		t.Fatalf("secondary metric title must be distinguishable: %+v", metrics.Metrics)
	}

	points, _, _, err := store.scanPointsPage(t.Context(), "dir-legacy", "latency", 100, "")
	if err != nil {
		t.Fatal(err)
	}
	values := map[float64]bool{}
	var orderPoint *metricPoint
	for i := range points {
		values[points[i].Value] = true
		if points[i].At == nil && points[i].Order != nil {
			orderPoint = &points[i]
		}
	}
	if !values[90] || !values[95] || values[120] {
		t.Fatalf("points must keep valid readings and drop invalid: %v", values)
	}
	if orderPoint == nil || *orderPoint.Order != 7 {
		t.Fatalf("order-only point missing: %+v", orderPoint)
	}
	for _, p := range points {
		if p.MetricID != "latency" {
			if !strings.Contains(p.Note, "suspect") {
				t.Fatalf("suspect quality must be annotated: %+v", p)
			}
		}
	}

	// Second access is idempotent: no second import commit and no legacy_changed for unchanged old collections.
	again, err := store.ensureLegacyImport(t.Context(), legacyDir)
	if err != nil || again.SourceDigest != receipt.SourceDigest {
		t.Fatalf("second ensure: %+v %v", again, err)
	}
	if records.commitCount() != 1 {
		t.Fatalf("second access committed %d batches", records.commitCount())
	}
	changed, err := store.legacyChanged(t.Context(), "dir-legacy")
	if err != nil || changed {
		t.Fatalf("legacyChanged = %v err=%v", changed, err)
	}
}

func TestLegacyImportSkipDoesNotFallBackToOtherTenure(t *testing.T) {
	records, store, _, _ := newTestStore(t)
	// Newer winner tenure is hidden; an older fully eligible tenure exists and must not be used as fallback.
	seedEligibleLegacy(t, records, "dir-legacy", "tenure-new", "cycle-new")
	// Rewrite the winner controls as hidden by replacing the seeded key (same logical key).
	hidden := okrwire.ControlsState{
		DirectionID: "dir-legacy", TenureID: "tenure-new",
		Controls: okrwire.Controls{UIVisible: false, TargetAccepted: true},
	}
	existing, err := store.get(t.Context(), okrStateCollection, okrControlsKey("dir-legacy", "tenure-new"))
	if err != nil || existing == nil {
		t.Fatalf("seeded controls missing: %v", err)
	}
	if _, err := records.Commit(context.Background(), modapi.RecordCommitRequest{Ops: []modapi.RecordOperation{
		{Op: modapi.RecordOpPut, Collection: okrStateCollection, Key: okrKey(okrControlsKey("dir-legacy", "tenure-new")),
			Expected: expectedRevision(existing), SortKey: []byte(okrControlsKey("dir-legacy", "tenure-new")), Data: mustMarshal(t, hidden)},
	}}); err != nil {
		t.Fatal(err)
	}
	receipt, err := store.ensureLegacyImport(t.Context(), legacyDir)
	if err != nil {
		t.Fatal(err)
	}
	if receipt.SkippedReason != legacySkipNotVisible {
		t.Fatalf("skip reason = %q", receipt.SkippedReason)
	}
	if okr, _, _ := store.loadOKR(t.Context(), "dir-legacy"); okr != nil {
		t.Fatalf("hidden winner must not import OKR, got %+v", okr)
	}
}

func TestLegacyProjectionEnabledAndDisabled(t *testing.T) {
	records, store, _, _ := newTestStore(t)
	seedEligibleLegacy(t, records, "dir-legacy", "tenure-legacy", "cycle-legacy")

	board, err := store.legacyProjection(t.Context(), legacyDir)
	if err != nil {
		t.Fatal(err)
	}
	if !board.Controls.UIVisible || !board.Controls.TargetAccepted || board.Cycle == nil {
		t.Fatalf("enabled projection: %+v", board)
	}
	if board.Cycle.Cycle.ID != "direction-okr" || board.Cycle.Cycle.Phase != okrwire.CyclePhaseTracking ||
		board.Cycle.Cycle.Status != okrwire.CycleStatusActive {
		t.Fatalf("cycle identity wrong: %+v", board.Cycle.Cycle)
	}
	if len(board.Cycle.KeyResults) != 1 || board.Cycle.KeyResults[0].Acceptance != "p95 below 100ms" {
		t.Fatalf("projected KRs: %+v", board.Cycle.KeyResults)
	}

	// Disable through the new store; projection must hide the cycle while retaining data.
	if _, err := store.saveOKR(t.Context(), legacyDir, okrSaveInput{
		Enabled: boolPtr(false),
	}); err != nil {
		t.Fatal(err)
	}
	board, err = store.legacyProjection(t.Context(), legacyDir)
	if err != nil {
		t.Fatal(err)
	}
	if board.Controls.UIVisible || board.Controls.TargetAccepted || board.Cycle != nil {
		t.Fatalf("disabled projection: %+v", board)
	}
	if _, _, err := store.loadOKR(t.Context(), "dir-legacy"); err != nil {
		t.Fatal(err)
	}
}

func TestOldRouteIgnoresLegacyQueryParameters(t *testing.T) {
	records, store, _, _ := newTestStore(t)
	seedEligibleLegacy(t, records, "dir-legacy", "tenure-legacy", "cycle-legacy")
	routes := okrRoutes(store)
	var oldRoute *workspaceRoute
	for i := range routes {
		if routes[i].path == "/okr/directions/{id}" {
			oldRoute = &routes[i]
		}
	}
	if oldRoute == nil {
		t.Fatal("old route missing")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/modules/task-workspace/okr/directions/{id}", oldRoute.handle)
	req := httptest.NewRequest(http.MethodGet,
		"/api/v1/modules/task-workspace/okr/directions/dir-legacy?tenure_id=x&presentation=1&view=list&page=2&observation_id=o1", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, "presentation") || strings.Contains(body, "collection_binding") {
		t.Fatalf("deprecated fields leaked: %s", body)
	}
	if !strings.Contains(body, `"direction-okr"`) {
		t.Fatalf("cycle id missing: %s", body)
	}
}

func TestNewOKRRouteServesPaginatedResponse(t *testing.T) {
	_, store, _, _ := newTestStore(t)
	store.ensureLegacyImport(t.Context(), legacyDir)
	if _, err := store.saveOKR(t.Context(), legacyDir, okrSaveInput{
		Enabled: boolPtr(true), Objective: strPtr("O"),
		KeyResults: &[]keyResultPatch{{ID: "kr1", Title: strPtr("KR")}},
	}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		if _, err := store.appendNote(t.Context(), legacyDir, okrNoteInput{
			KRID: "kr1", ID: "n" + string(rune('a'+i)), Text: "note",
		}); err != nil {
			t.Fatal(err)
		}
	}
	routes := okrRoutes(store)
	var newRoute *workspaceRoute
	for i := range routes {
		if routes[i].path == "/directions/{id}/okr" {
			newRoute = &routes[i]
		}
	}
	if newRoute == nil {
		t.Fatal("new route missing")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/modules/task-workspace/directions/{id}/okr", newRoute.handle)
	req := httptest.NewRequest(http.MethodGet,
		"/api/v1/modules/task-workspace/directions/dir-legacy/okr?kr_id=kr1&limit=2", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var page okrPage[progressNote]
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 2 || page.NextCursor == "" {
		t.Fatalf("page = %+v", page)
	}
}

func TestOKRGetToolRequiresLeadAuthority(t *testing.T) {
	records, store, _, lead := newTestStore(t)
	seedEligibleLegacy(t, records, "dir-legacy", "tenure-legacy", "cycle-legacy")
	tool := mustFindTool(t, store, "workspace_okr_get")

	lead.err = modapi.ErrWorkspaceLeadUnauthorized
	if _, err := tool.Run(t.Context(), modapi.ToolCall{Args: modapi.ToolArgs(`{"direction_id":"dir-legacy"}`)}); err == nil ||
		!strings.Contains(err.Error(), okrCodeUnauthorized) {
		t.Fatalf("denied error = %v", err)
	}
	lead.err = nil
	result, err := tool.Run(t.Context(), modapi.ToolCall{Args: modapi.ToolArgs(`{"direction_id":"dir-legacy"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Text, `"Reduce latency"`) {
		t.Fatalf("tool result missing objective: %s", result.Text)
	}
	if lead.calls < 2 {
		t.Fatalf("authority calls = %d", lead.calls)
	}
}

func mustFindTool(t *testing.T, store *okrStore, name string) modapi.MCPTool {
	t.Helper()
	for _, tool := range okrTools(store, testPrompts{}) {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("tool %s not registered", name)
	return modapi.MCPTool{}
}

func boolPtr(v bool) *bool { return &v }

func strPtr(v string) *string { return &v }
