package taskworkspace

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

func overviewListed(ids ...string) []modapi.WorkspaceDirection {
	out := make([]modapi.WorkspaceDirection, 0, len(ids))
	for i, id := range ids {
		out = append(out, modapi.WorkspaceDirection{
			ID:   modapi.WorkspaceDirectionID(id),
			Key:  modapi.WorkspaceDirectionKey(id),
			Name: "Direction " + id,
			At:   time.Date(2026, 12, 1, 0, i, 0, 0, time.UTC),
		})
	}
	return out
}

func seedOverviewMainAndReceipt(t *testing.T, records *commitCountRecords, id, name string, enabled bool) {
	t.Helper()
	now := time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC)
	okr := directionOKR{
		DirectionID: id,
		Revision:    1,
		Enabled:     enabled,
		Objective:   "Objective for " + name,
		KeyResults: []keyResult{{
			ID: "kr-1", Title: "First key result", Scale: "6 of 10", Status: "partial",
		}},
		UpdatedAt: now,
	}
	receipt := legacyImport{
		DirectionID: id,
		SourceHeads: map[string]uint64{
			okrStateCollection: 0, okrObservationCollection: 0,
			okrEvidenceCollection: 0, okrRollupCollection: 0,
		},
		ImportedAt: now,
	}
	ops := []modapi.RecordOperation{
		seedOpWithData(directionOKRCollection, okrMainKey(modapi.WorkspaceDirectionKey(id)), []byte(okrMainKey(modapi.WorkspaceDirectionKey(id))), mustMarshal(t, okr)),
		seedOpWithData(directionOKRCollection, okrImportKey(modapi.WorkspaceDirectionKey(id)), []byte(okrImportKey(modapi.WorkspaceDirectionKey(id))), mustMarshal(t, receipt)),
	}
	if _, err := records.Commit(context.Background(), modapi.RecordCommitRequest{Ops: ops}); err != nil {
		t.Fatalf("seed overview %s: %v", id, err)
	}
}

func TestOverviewItemsFollowDirectionsOrderAndFiltering(t *testing.T) {
	records, store, reader, _ := newTestStore(t)
	reader.listed = []modapi.WorkspaceDirection{
		{ID: "dir-jp", Name: "日语学习"},
		{ID: "dir-code", Name: "代码重构"},
		{ID: "dir-metrics", Name: "独立观测"},
		{ID: "dir-disabled", Name: "已关闭目标"},
		{ID: "dir-ended", Name: "已结束方向", EndedAt: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)},
		{ID: "dir-empty", Name: "尚无目标"},
	}

	seedOverviewMainAndReceipt(t, records, "dir-jp", "日语学习", true)
	seedOverviewMainAndReceipt(t, records, "dir-code", "代码重构", true)
	// Metrics enabled but OKR never enabled: no row.
	if _, err := store.saveMetrics(t.Context(), dirNamed("dir-metrics"), metricsSaveInput{
		Enabled: boolPtr(true),
	}); err != nil {
		t.Fatalf("save metrics-only: %v", err)
	}
	// OKR enabled then turned off: no row.
	if _, err := store.saveOKR(t.Context(), dirNamed("dir-disabled"), okrSaveInput{
		Enabled: boolPtr(true), Objective: strPtr("Temporary"),
	}); err != nil {
		t.Fatalf("enable disabled dir: %v", err)
	}
	if _, err := store.saveOKR(t.Context(), dirNamed("dir-disabled"), okrSaveInput{
		Enabled: boolPtr(false),
	}); err != nil {
		t.Fatalf("disable dir: %v", err)
	}
	seedOverviewMainAndReceipt(t, records, "dir-ended", "已结束方向", true)

	resp, err := store.overview(t.Context())
	if err != nil {
		t.Fatalf("overview: %v", err)
	}
	if len(resp.Items) != 2 {
		t.Fatalf("items = %d (%+v), want 2", len(resp.Items), resp.Items)
	}
	if resp.Items[0].DirectionID != "dir-jp" || resp.Items[0].DirectionName != "日语学习" {
		t.Fatalf("first item = %+v", resp.Items[0])
	}
	if resp.Items[1].DirectionID != "dir-code" {
		t.Fatalf("order not preserved: %+v", resp.Items)
	}
	item := resp.Items[0]
	if item.Objective != "Objective for 日语学习" {
		t.Fatalf("objective = %q", item.Objective)
	}
	if len(item.KeyResults) != 1 {
		t.Fatalf("krs = %+v", item.KeyResults)
	}
	kr := item.KeyResults[0]
	if kr.ID != "kr-1" || kr.Title != "First key result" || kr.Scale != "6 of 10" || kr.Status != "partial" {
		t.Fatalf("kr summary = %+v", kr)
	}
	if item.UpdatedAt.IsZero() || item.LegacyChanged {
		t.Fatalf("updated/legacy = %+v", item)
	}
	// The overview must never embed criteria, notes or linked task ids.
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"criteria", "linked_task_ids", "notes", "metrics", "points", "guardrails"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("overview payload contains %q: %s", forbidden, raw)
		}
	}
}

func TestOverviewEmptyWhenNoAccessibleActiveDirections(t *testing.T) {
	_, store, reader, _ := newTestStore(t)
	reader.listed = nil

	resp, err := store.overview(t.Context())
	if err != nil {
		t.Fatalf("overview: %v", err)
	}
	if resp.Items == nil || len(resp.Items) != 0 {
		t.Fatalf("items = %#v, want non-nil empty slice", resp.Items)
	}

	reader.listed = []modapi.WorkspaceDirection{{ID: "d1", EndedAt: time.Now()}}
	resp, err = store.overview(t.Context())
	if err != nil {
		t.Fatalf("overview ended-only: %v", err)
	}
	if len(resp.Items) != 0 {
		t.Fatalf("ended direction leaked: %+v", resp.Items)
	}
}

func TestOverviewLazyImportIsolatesCorruptLegacyDirection(t *testing.T) {
	records, store, reader, _ := newTestStore(t)
	reader.listed = []modapi.WorkspaceDirection{
		{ID: "dir-good", Name: "Good", TenureID: "tenure-good"},
		{ID: "dir-bad", Name: "Bad", TenureID: "tenure-bad"},
	}
	reader.dirs["dir-good"] = modapi.WorkspaceDirection{ID: "dir-good", TenureID: "tenure-good"}
	reader.dirs["dir-bad"] = modapi.WorkspaceDirection{ID: "dir-bad", TenureID: "tenure-bad"}
	seedEligibleLegacy(t, records, "dir-good", "tenure-good", "cycle-good")
	// Corrupt active pointer for dir-bad: its import fails while dir-good imports cleanly.
	corruptPointer := []byte("{not-json")
	if _, err := records.Commit(context.Background(), modapi.RecordCommitRequest{Ops: []modapi.RecordOperation{
		seedOpWithData(okrStateCollection, okrActiveKey("dir-bad", "tenure-bad"),
			okrActivePrefix("dir-bad"), corruptPointer),
	}}); err != nil {
		t.Fatalf("seed corrupt pointer: %v", err)
	}

	resp, err := store.overview(t.Context())
	if err != nil {
		t.Fatalf("one corrupt direction must not fail overview: %v", err)
	}
	if len(resp.Items) != 1 || resp.Items[0].DirectionID != "dir-good" {
		t.Fatalf("items = %+v, want only dir-good", resp.Items)
	}
	if resp.Items[0].LegacyChanged {
		t.Fatalf("freshly imported direction should not be marked changed: %+v", resp.Items[0])
	}
	// The failed direction got no receipt; a later overview retries the import path instead of poisoning the page.
	if receipt, err := store.readReceipt(t.Context(), "dir-bad"); err == nil && receipt != nil {
		t.Fatal("corrupt direction unexpectedly got an import receipt")
	}
}

// cappedGetRecords emulates the engine prefix consumption bound: every Get is limited to maxKeys and Consumed is the
// consumed prefix length.
type cappedGetRecords struct {
	*commitCountRecords
	maxKeys int
	gets    []int
}

func (c *cappedGetRecords) Get(ctx context.Context, query modapi.RecordGetQuery) (modapi.RecordGetResult, error) {
	want := len(query.Keys)
	c.gets = append(c.gets, want)
	limit := want
	if c.maxKeys > 0 && limit > c.maxKeys {
		limit = c.maxKeys
	}
	sub := query
	sub.Keys = query.Keys[:limit]
	result, err := c.commitCountRecords.Get(ctx, sub)
	if err != nil {
		return result, err
	}
	result.Consumed = limit
	return result, nil
}

func TestOverviewBatchGetChunksAt128AndHonorsConsumed(t *testing.T) {
	base, store, reader, _ := newTestStore(t)
	const dirCount = 130
	reader.listed = make([]modapi.WorkspaceDirection, 0, dirCount)
	for i := 0; i < dirCount; i++ {
		id := "dir-" + padID(i)
		reader.listed = append(reader.listed, modapi.WorkspaceDirection{ID: modapi.WorkspaceDirectionID(id), Name: id})
		seedOverviewMainAndReceipt(t, base, id, id, true)
	}
	capped := &cappedGetRecords{commitCountRecords: base, maxKeys: 7}
	store.records = capped

	resp, err := store.overview(t.Context())
	if err != nil {
		t.Fatalf("overview: %v", err)
	}
	if len(resp.Items) != dirCount {
		t.Fatalf("items = %d, want %d (Consumed suffix handling)", len(resp.Items), dirCount)
	}
	for i, got := range resp.Items {
		want := "dir-" + padID(i)
		if got.DirectionID != want {
			t.Fatalf("item %d id = %q, want %q", i, got.DirectionID, want)
		}
	}
	if len(capped.gets) == 0 {
		t.Fatal("expected batched Gets")
	}
	for _, n := range capped.gets {
		if n > modapi.RecordGetKeys {
			t.Fatalf("Get requested %d keys, batch bound is %d", n, modapi.RecordGetKeys)
		}
	}
}

// headSpyRecords counts the one-row high-water scans legacyHeads performs.
type headSpyRecords struct {
	*commitCountRecords
	headScans atomic.Int64
}

func (h *headSpyRecords) Scan(ctx context.Context, query modapi.RecordScanQuery) (modapi.RecordScanResult, error) {
	if len(query.Lower) == 0 && query.Limit == 1 {
		h.headScans.Add(1)
	}
	return h.commitCountRecords.Scan(ctx, query)
}

func TestOverviewLegacyChangedIsScopedPerDirectionAndHeadsComputedOnce(t *testing.T) {
	records, store, reader, _ := newTestStore(t)
	reader.listed = []modapi.WorkspaceDirection{
		{ID: "dir-a", Name: "A"},
		{ID: "dir-b", Name: "B"},
	}
	// Real imports establish receipts and digests for both enabled directions.
	if _, err := store.saveOKR(t.Context(), dirNamed("dir-a"), okrSaveInput{
		Enabled: boolPtr(true), Objective: strPtr("A"),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.saveOKR(t.Context(), dirNamed("dir-b"), okrSaveInput{
		Enabled: boolPtr(true), Objective: strPtr("B"),
	}); err != nil {
		t.Fatal(err)
	}

	spy := &headSpyRecords{commitCountRecords: records}
	store.records = spy

	// Advance only dir-a's legacy state collection with one new pointer record.
	pointer := okrActivePointer{
		DirectionID: okrwire.DirectionID("dir-a"), TenureID: "tenure-a", CycleID: "",
	}
	if _, err := records.Commit(context.Background(), modapi.RecordCommitRequest{Ops: []modapi.RecordOperation{
		seedOpWithData(okrStateCollection, okrActiveKey("dir-a", "tenure-a"),
			okrActivePrefix("dir-a"), mustMarshal(t, pointer)),
	}}); err != nil {
		t.Fatal(err)
	}

	resp, err := store.overview(t.Context())
	if err != nil {
		t.Fatalf("overview: %v", err)
	}
	if len(resp.Items) != 2 {
		t.Fatalf("items = %+v", resp.Items)
	}
	flags := map[string]bool{}
	for _, item := range resp.Items {
		flags[item.DirectionID] = item.LegacyChanged
	}
	if !flags["dir-a"] {
		t.Fatalf("dir-a should be legacy_changed: %+v", resp.Items)
	}
	if flags["dir-b"] {
		t.Fatalf("dir-b must not inherit dir-a legacy change: %+v", resp.Items)
	}
	if got := spy.headScans.Load(); got != int64(len(legacyHeadCollections)) {
		t.Fatalf("legacyHeads scans = %d, want one per collection (%d)", got, len(legacyHeadCollections))
	}
}

func TestOverviewIsolatesCorruptMainRecord(t *testing.T) {
	records, store, reader, _ := newTestStore(t)
	reader.listed = []modapi.WorkspaceDirection{
		{ID: "dir-good", Name: "Good"},
		{ID: "dir-broken", Name: "Broken"},
	}
	seedOverviewMainAndReceipt(t, records, "dir-good", "Good", true)
	broken := []byte("{broken-json")
	if _, err := records.Commit(context.Background(), modapi.RecordCommitRequest{Ops: []modapi.RecordOperation{
		seedOpWithData(directionOKRCollection, okrMainKey("dir-broken"),
			[]byte(okrMainKey("dir-broken")), broken),
		seedOpWithData(directionOKRCollection, okrImportKey("dir-broken"),
			[]byte(okrImportKey("dir-broken")), mustMarshal(t, legacyImport{
				DirectionID: "dir-broken",
				SourceHeads: map[string]uint64{},
			})),
	}}); err != nil {
		t.Fatal(err)
	}

	resp, err := store.overview(t.Context())
	if err != nil {
		t.Fatalf("overview: %v", err)
	}
	if len(resp.Items) != 1 || resp.Items[0].DirectionID != "dir-good" {
		t.Fatalf("items = %+v", resp.Items)
	}
}

type overviewHTTPConfig struct {
	modapi.WorkspaceConfigPort
	directionsCalls atomic.Int64
	checkCalls      atomic.Int64
	checkOK         bool
	listed          []modapi.WorkspaceDirection
}

func (c *overviewHTTPConfig) CheckTarget(w http.ResponseWriter, _ *http.Request) bool {
	c.checkCalls.Add(1)
	if !c.checkOK {
		w.WriteHeader(http.StatusForbidden)
		return false
	}
	return true
}

func (c *overviewHTTPConfig) Directions(context.Context) ([]modapi.WorkspaceDirection, error) {
	c.directionsCalls.Add(1)
	return c.listed, nil
}

func TestOverviewHTTPRouteGuardsAndShape(t *testing.T) {
	records, _, reader, _ := newTestStore(t)
	reader.listed = overviewListed("dir-jp", "dir-code")
	seedOverviewMainAndReceipt(t, records, "dir-jp", "日语学习", true)
	seedOverviewMainAndReceipt(t, records, "dir-code", "代码重构", true)

	config := &overviewHTTPConfig{checkOK: true, listed: reader.listed}
	h := &customHost{
		mux:     http.NewServeMux(),
		records: records,
		todos: &spyTodoPort{
			config:        config,
			orchestration: stubOrchestration{},
			governance:    stubGovernance{},
		},
	}
	if err := (Module{}).Register(h); err != nil {
		t.Fatal(err)
	}

	send := func(header string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, modapi.TaskWorkspacePath+"/okr/overview", nil)
		if header != "" {
			req.Header.Set(roleHeader, header)
		}
		rec := httptest.NewRecorder()
		h.mux.ServeHTTP(rec, req)
		return rec
	}

	// Restricted role is rejected before the target/port and Directions are touched.
	rec := send("readonly")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("readonly status = %d, want 403", rec.Code)
	}
	if config.directionsCalls.Load() != 0 || config.checkCalls.Load() != 0 {
		t.Fatalf("guard leaked: directions=%d checks=%d", config.directionsCalls.Load(), config.checkCalls.Load())
	}

	// CheckTarget refusal is enforced by addWorkspaceRoutes.
	config.checkOK = false
	rec = send("full")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("target refused status = %d, want 403", rec.Code)
	}
	if config.directionsCalls.Load() != 0 {
		t.Fatalf("Directions called despite target refusal")
	}
	config.checkOK = true

	rec = send("")
	if rec.Code != http.StatusOK {
		t.Fatalf("overview status = %d body=%s", rec.Code, rec.Body.String())
	}
	var body okrOverviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v body=%s", err, rec.Body.String())
	}
	if len(body.Items) != 2 || body.Items[0].DirectionID != "dir-jp" {
		t.Fatalf("body = %+v", body)
	}
	if config.directionsCalls.Load() != 1 {
		t.Fatalf("Directions calls = %d, want 1", config.directionsCalls.Load())
	}
}
