package taskworkspace

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

func newSeededOKR(t *testing.T, store *okrStore) {
	t.Helper()
	if _, err := store.saveOKR(t.Context(), okrSaveInput{
		DirectionID: "dir-legacy",
		Enabled:     boolPtr(true),
		Objective:   strPtr("Ship lightweight OKRs"),
		KeyResults:  &[]keyResultPatch{{ID: "kr1", Title: strPtr("KR one")}},
	}); err != nil {
		t.Fatalf("create OKR: %v", err)
	}
}

// TestSaveBareKRWithoutCriteriaEvidenceCommitOrRevision proves a legal KR with only an id and title is accepted:
// missing criteria, evidence, commits, linked tasks and revision must never block a write.
func TestSaveBareKRWithoutCriteriaEvidenceCommitOrRevision(t *testing.T) {
	_, store, _, _ := newTestStore(t)
	tool := mustFindTool(t, store, "workspace_okr_save")
	args := `{"direction_id":"dir-legacy","enabled":true,"objective":"O","key_results":[{"id":"kr1","title":"Bare KR"}]}`
	result, err := tool.Run(t.Context(), modapi.ToolCall{Args: modapi.ToolArgs(args)})
	if err != nil {
		t.Fatalf("bare KR save rejected: %v", err)
	}
	var out writeResult
	if err := json.Unmarshal([]byte(result.Text), &out); err != nil {
		t.Fatalf("decode result %q: %v", result.Text, err)
	}
	if out.Revision != 1 || out.Replayed {
		t.Fatalf("create result = %+v", out)
	}
	okr, _, err := store.loadOKR(t.Context(), "dir-legacy")
	if err != nil || okr == nil || len(okr.KeyResults) != 1 {
		t.Fatalf("stored OKR: %+v err=%v", okr, err)
	}
	kr := okr.KeyResults[0]
	if kr.Title != "Bare KR" || kr.Criteria == nil || len(kr.Criteria) != 0 || kr.LinkedTaskIDs == nil || len(kr.LinkedTaskIDs) != 0 {
		t.Fatalf("bare KR fields: %+v", kr)
	}
}

func TestSaveRequiresChangeAndObjectiveOnCreate(t *testing.T) {
	_, store, _, _ := newTestStore(t)
	if _, err := store.saveOKR(t.Context(), okrSaveInput{DirectionID: "dir-legacy"}); err == nil ||
		!strings.Contains(err.Error(), okrCodeInvalidArgument) {
		t.Fatalf("empty save err = %v", err)
	}
	if _, err := store.saveOKR(t.Context(), okrSaveInput{
		DirectionID: "dir-legacy", Enabled: boolPtr(true),
	}); err == nil {
		t.Fatal("create without objective must fail")
	}
}

func TestRevisionConflictReplayAndIDConflict(t *testing.T) {
	_, store, _, _ := newTestStore(t)
	newSeededOKR(t, store)

	stale := uint64(99)
	_, err := store.saveOKR(t.Context(), okrSaveInput{
		DirectionID: "dir-legacy", Revision: &stale, Objective: strPtr("Changed"),
	})
	if err == nil || !strings.Contains(err.Error(), okrCodeRevisionConflict) ||
		!strings.Contains(err.Error(), "current revision 1") {
		t.Fatalf("stale revision err = %v", err)
	}

	note := okrNoteInput{DirectionID: "dir-legacy", KRID: "kr1", ID: "n1", Text: "first"}
	first, err := store.appendNote(t.Context(), note)
	if err != nil || first.Revision != 2 || first.ID != "n1" {
		t.Fatalf("first note: %+v err=%v", first, err)
	}
	replay, err := store.appendNote(t.Context(), note)
	if err != nil || !replay.Replayed || replay.Revision != 2 {
		t.Fatalf("replay = %+v err=%v", replay, err)
	}
	note.Text = "different"
	if _, err := store.appendNote(t.Context(), note); err == nil ||
		!strings.Contains(err.Error(), okrCodeIDConflict) {
		t.Fatalf("same id different content err = %v", err)
	}
}

func TestNotePagination513(t *testing.T) {
	_, store, _, _ := newTestStore(t)
	newSeededOKR(t, store)
	for i := 0; i < 513; i++ {
		id := "n" + padID(i)
		if _, err := store.appendNote(t.Context(), okrNoteInput{
			DirectionID: "dir-legacy", KRID: "kr1", ID: id, Text: "note",
		}); err != nil {
			t.Fatalf("note %d: %v", i, err)
		}
	}

	// Default embedded view keeps only the newest 3.
	full, err := store.getOKR(t.Context(), okrGetInput{DirectionID: "dir-legacy"})
	if err != nil {
		t.Fatal(err)
	}
	resp := full.(okrGetResponse)
	embedded := resp.Notes["kr1"]
	if len(embedded.Items) != 3 {
		t.Fatalf("embedded notes = %d, want 3", len(embedded.Items))
	}
	if embedded.NextCursor == "" {
		t.Fatal("embedded notes page must expose next_cursor when more exist")
	}

	// Paginated scan collects all 513 with no duplicates and newest-first order.
	seen := map[string]bool{}
	var cursor string
	for {
		pageAny, err := store.getOKR(t.Context(), okrGetInput{
			DirectionID: "dir-legacy", KRID: "kr1", Limit: 100, Cursor: cursor,
		})
		if err != nil {
			t.Fatal(err)
		}
		page := pageAny.(okrPage[progressNote])
		for _, n := range page.Items {
			if seen[n.ID] {
				t.Fatalf("duplicate note %s across pages", n.ID)
			}
			seen[n.ID] = true
		}
		if page.NextCursor == "" {
			break
		}
		if page.NextCursor == cursor {
			t.Fatal("cursor did not advance")
		}
		cursor = page.NextCursor
	}
	if len(seen) != 513 {
		t.Fatalf("collected %d notes, want 513", len(seen))
	}
}

func padID(i int) string {
	const digits = "0123456789"
	var b [3]byte
	b[0] = digits[(i/100)%10]
	b[1] = digits[(i/10)%10]
	b[2] = digits[i%10]
	return string(b[:])
}

func TestImportCapacityRejectsWithoutHalfCommit(t *testing.T) {
	records, store, _, _ := newTestStore(t)
	// Seed an active visible cycle with 17 KRs (over the 16-KR bound).
	cycle := legacyCycleWithKRs("dir-legacy", "tenure-legacy", "cycle-legacy", 17)
	pointer := okrActivePointer{DirectionID: "dir-legacy", TenureID: "tenure-legacy", CycleID: "cycle-legacy", UpdatedAt: time.Now()}
	controls := okrwireControlsVisible("dir-legacy", "tenure-legacy")
	ops := []modapi.RecordOperation{
		seedOpWithData(okrStateCollection, okrActiveKey("dir-legacy", "tenure-legacy"), okrActivePrefix("dir-legacy"), mustMarshal(t, pointer)),
		seedOpWithData(okrStateCollection, okrCycleKey("dir-legacy", "tenure-legacy", "cycle-legacy"), okrDirectionCyclePrefix("dir-legacy"), mustMarshal(t, cycle)),
		seedOpWithData(okrStateCollection, okrControlsKey("dir-legacy", "tenure-legacy"), okrControlsPrefix("dir-legacy"), mustMarshal(t, controls)),
	}
	if _, err := records.Commit(context.Background(), modapi.RecordCommitRequest{Ops: ops}); err != nil {
		t.Fatal(err)
	}
	before := records.commitCount()
	_, err := store.ensureLegacyImport(t.Context(), "dir-legacy")
	if err == nil || !strings.Contains(err.Error(), okrCodeTooLarge) {
		t.Fatalf("capacity err = %v", err)
	}
	if got := records.commitCount(); got != before {
		t.Fatalf("import committed %d batches after rejection", got-before)
	}
	if receipt, _ := store.get(t.Context(), directionOKRCollection, okrImportKey("dir-legacy")); receipt != nil {
		t.Fatal("receipt must not be written on failed import")
	}
	if main, _ := store.get(t.Context(), directionOKRCollection, okrMainKey("dir-legacy")); main != nil {
		t.Fatal("main OKR record must not be partially committed")
	}
}

func legacyCycleWithKRs(direction, tenure, cycleID string, count int) okrwire.CycleSnapshot {
	krs := make([]okrwire.CycleKeyResult, 0, count)
	for i := 0; i < count; i++ {
		krs = append(krs, okrwire.CycleKeyResult{
			ID: okrwire.CycleKeyResultID("kr-" + padID(i)), Title: "KR", Status: okrwire.KeyResultMet,
			Acceptance: "criteria", Reason: "reason",
		})
	}
	return okrwire.CycleSnapshot{
		Cycle: okrwire.Cycle{
			ID: okrwire.CycleID(cycleID), Title: "wave", Objective: "O",
			Phase: okrwire.CyclePhaseTracking, Status: okrwire.CycleStatusActive,
			PeriodStart: time.Now().Add(-24 * time.Hour), PeriodEnd: time.Now(),
		},
		KeyResults: krs, Revision: 1, UpdatedAt: time.Now(),
	}
}

func okrwireControlsVisible(direction, tenure string) okrwire.ControlsState {
	return okrwire.ControlsState{
		DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(tenure),
		Controls: okrwire.Controls{UIVisible: true, TargetAccepted: true},
	}
}

func TestConcurrentFirstImport(t *testing.T) {
	records, store, _, _ := newTestStore(t)
	seedEligibleLegacy(t, records, "dir-legacy", "tenure-legacy", "cycle-legacy")

	const n = 20
	var wg sync.WaitGroup
	errs := make(chan error, n)
	receipts := make(chan *legacyImport, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := store.ensureLegacyImport(context.Background(), "dir-legacy")
			if err != nil {
				errs <- err
				return
			}
			receipts <- r
		}()
	}
	wg.Wait()
	close(errs)
	close(receipts)
	for err := range errs {
		t.Fatalf("concurrent import: %v", err)
	}
	var first *legacyImport
	for r := range receipts {
		if first == nil {
			first = r
		} else if r.SourceDigest != first.SourceDigest {
			t.Fatal("concurrent imports produced different receipts")
		}
	}
	// Exactly one receipt and one main record in the new collection.
	receipt, err := store.get(t.Context(), directionOKRCollection, okrImportKey("dir-legacy"))
	if err != nil || receipt == nil {
		t.Fatalf("receipt missing: %v", err)
	}
	main, err := store.get(t.Context(), directionOKRCollection, okrMainKey("dir-legacy"))
	if err != nil || main == nil {
		t.Fatalf("main record missing: %v", err)
	}
	if got := records.commitCount(); got != 1 {
		t.Fatalf("same-direction first import committed %d batches, want exactly 1", got)
	}
}

func TestImportBudgetStopsAtBatchLimit(t *testing.T) {
	budget := &importBudget{}
	if err := budget.charge(importMaxOps, 1); err != nil {
		t.Fatal(err)
	}
	err := budget.charge(1, 0)
	if err == nil || !strings.Contains(err.Error(), okrCodeTooLarge) {
		t.Fatalf("op limit err = %v", err)
	}
	budget2 := &importBudget{}
	if err := budget2.charge(0, importMaxBytes+1); err == nil {
		t.Fatal("byte budget must stop")
	}
}

func TestLegacyChangedDoesNotDecodeCorruptSnapshot(t *testing.T) {
	records, store, _, _ := newTestStore(t)
	seedEligibleLegacy(t, records, "dir-legacy", "tenure-legacy", "cycle-legacy")
	if _, err := store.ensureLegacyImport(t.Context(), "dir-legacy"); err != nil {
		t.Fatal(err)
	}
	// Corrupt the selected snapshot bytes after import; change detection hashes raw bytes and
	// must not decode-block the new read path.
	key := okrCycleKey("dir-legacy", "tenure-legacy", "cycle-legacy")
	records.mu.Lock()
	rec := records.collections[okrStateCollection][key]
	rec.Data = []byte("{not-json")
	records.collections[okrStateCollection][key] = rec
	records.mu.Unlock()
	receipt, err := store.readReceipt(t.Context(), "dir-legacy")
	if err != nil {
		t.Fatal(err)
	}
	digest, err := store.computeLegacyDigest(t.Context(), "dir-legacy", "tenure-legacy", "cycle-legacy")
	if err != nil {
		t.Fatalf("digest recompute must tolerate corrupt raw snapshot: %v", err)
	}
	if digest == receipt.SourceDigest {
		t.Fatal("corrupt snapshot bytes should change the raw digest")
	}
}

func TestOtherDirectionChangeDoesNotFlagLegacyChanged(t *testing.T) {
	records, store, _, _ := newTestStore(t)
	seedEligibleLegacy(t, records, "dir-legacy", "tenure-legacy", "cycle-legacy")
	if _, err := store.ensureLegacyImport(t.Context(), "dir-legacy"); err != nil {
		t.Fatal(err)
	}

	// Another direction writes into the same old collection: collection HighSeq moves, but A's digest is unchanged.
	otherPointer := okrActivePointer{DirectionID: "dir-other", TenureID: "t", CycleID: "c", UpdatedAt: time.Now()}
	if _, err := records.Commit(context.Background(), modapi.RecordCommitRequest{Ops: []modapi.RecordOperation{
		{Op: modapi.RecordOpPut, Collection: okrStateCollection,
			Key: okrKey(okrActiveKey("dir-other", "t")), Expected: 0,
			SortKey: []byte(okrActiveKey("dir-other", "t")), Data: mustMarshal(t, otherPointer)},
	}}); err != nil {
		t.Fatal(err)
	}
	changed, err := store.legacyChanged(t.Context(), "dir-legacy")
	if err != nil || changed {
		t.Fatalf("other-direction change reported: changed=%v err=%v", changed, err)
	}

	// A new observation under A changes A's digest and must flag.
	obs := okrwire.Observation{ID: "obs-new", SeriesID: "primary", Value: 1, MeasuredAt: time.Now()}
	if _, err := records.Commit(context.Background(), modapi.RecordCommitRequest{Ops: []modapi.RecordOperation{
		seedOpWithData(okrObservationCollection, "obs-new",
			okrObservationPrefix("dir-legacy", "tenure-legacy", "cycle-legacy"), mustMarshal(t, obs)),
	}}); err != nil {
		t.Fatal(err)
	}
	changed, err = store.legacyChanged(t.Context(), "dir-legacy")
	if err != nil || !changed {
		t.Fatalf("same-direction change not reported: changed=%v err=%v", changed, err)
	}
}

func TestDisableAndReenableRetainsData(t *testing.T) {
	_, store, _, _ := newTestStore(t)
	newSeededOKR(t, store)
	if _, err := store.appendNote(t.Context(), okrNoteInput{
		DirectionID: "dir-legacy", KRID: "kr1", ID: "n1", Text: "keep me",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.saveOKR(t.Context(), okrSaveInput{
		DirectionID: "dir-legacy", Enabled: boolPtr(false),
	}); err != nil {
		t.Fatal(err)
	}
	okr, _, _ := store.loadOKR(t.Context(), "dir-legacy")
	if okr.Enabled || len(okr.KeyResults) != 1 {
		t.Fatalf("disabled record lost data: %+v", okr)
	}
	notes, _ := store.latestNotes(t.Context(), "dir-legacy", "kr1", 10)
	if len(notes) != 1 {
		t.Fatalf("notes removed on disable: %d", len(notes))
	}
	if _, err := store.saveOKR(t.Context(), okrSaveInput{
		DirectionID: "dir-legacy", Enabled: boolPtr(true),
	}); err != nil {
		t.Fatal(err)
	}
	okr, _, _ = store.loadOKR(t.Context(), "dir-legacy")
	if !okr.Enabled || len(okr.KeyResults) != 1 {
		t.Fatalf("re-enable lost data: %+v", okr)
	}
}

func TestMetricZeroValueAndOutOfOrderReadings(t *testing.T) {
	_, store, _, _ := newTestStore(t)
	if _, err := store.saveMetrics(t.Context(), metricsSaveInput{
		DirectionID: "dir-legacy", Enabled: boolPtr(true),
		Metrics: &[]metricPatch{{ID: "m1", Title: strPtr("Score")}},
	}); err != nil {
		t.Fatal(err)
	}
	older := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	newer := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	if _, err := store.recordPoint(t.Context(), metricRecordInput{
		DirectionID: "dir-legacy", MetricID: "m1", ID: "p-old", Value: okrFloatPtr(5), At: &older,
	}); err != nil {
		t.Fatal(err)
	}
	// Zero is a real value and must be retained.
	if _, err := store.recordPoint(t.Context(), metricRecordInput{
		DirectionID: "dir-legacy", MetricID: "m1", ID: "p-zero", Value: okrFloatPtr(0), At: &newer,
	}); err != nil {
		t.Fatal(err)
	}
	pageAny, err := store.getOKR(t.Context(), okrGetInput{
		DirectionID: "dir-legacy", MetricID: "m1", Limit: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	page := pageAny.(okrPage[metricPoint])
	if len(page.Items) != 2 || page.Items[0].Value != 0 || page.Items[1].Value != 5 {
		t.Fatalf("points order/values: %+v", page.Items)
	}
	full, err := store.getOKR(t.Context(), okrGetInput{DirectionID: "dir-legacy"})
	if err != nil {
		t.Fatal(err)
	}
	resp := full.(okrGetResponse)
	if resp.Metrics == nil || !resp.Metrics.Enabled || len(resp.Points["m1"].Items) != 2 {
		t.Fatalf("metrics response: %+v", resp)
	}
}

func TestMetricsIndependentOfOKR(t *testing.T) {
	_, store, _, _ := newTestStore(t)
	if _, err := store.saveMetrics(t.Context(), metricsSaveInput{
		DirectionID: "dir-legacy", Enabled: boolPtr(true),
		Metrics: &[]metricPatch{{ID: "m1", Title: strPtr("Score")}},
	}); err != nil {
		t.Fatal(err)
	}
	// No OKR record exists yet; reading metrics must work and OKR stays null.
	resp, err := store.getOKR(t.Context(), okrGetInput{DirectionID: "dir-legacy"})
	if err != nil {
		t.Fatal(err)
	}
	got := resp.(okrGetResponse)
	if got.OKR != nil || got.Metrics == nil {
		t.Fatalf("independent metrics: okr=%v metrics=%v", got.OKR != nil, got.Metrics != nil)
	}
}

func TestHTTPUnknownDirection404(t *testing.T) {
	_, store, _, _ := newTestStore(t)
	routes := okrRoutes(store)
	var route *workspaceRoute
	for i := range routes {
		if routes[i].path == "/directions/{id}/okr" {
			route = &routes[i]
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/modules/task-workspace/directions/{id}/okr", route.handle)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet,
		"/api/v1/modules/task-workspace/directions/missing/okr", nil)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
}
