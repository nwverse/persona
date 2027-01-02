package taskworkspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

func wantOKRCode(t *testing.T, err error, code string) {
	t.Helper()
	var apiErr *okrAPIError
	if !errors.As(err, &apiErr) || apiErr.code != code {
		t.Fatalf("err = %v, want code %s", err, code)
	}
}

// ---- nullable fields decode strictly ----

func TestTableWithUnknownFieldIsRejectedAndKeepsStoredTable(t *testing.T) {
	records, store, _, _ := newTestStore(t)
	tool := mustFindTool(t, store, "workspace_metrics_save")
	run := func(args string) error {
		_, err := tool.Run(t.Context(), modapi.ToolCall{Args: modapi.ToolArgs(args)})
		return err
	}
	if err := run(`{"direction_id":"dir-legacy","enabled":true,"table":{"columns":["a"],"rows":[["x"]]}}`); err != nil {
		t.Fatal(err)
	}
	before, commits := mustMetricsRecord(t, store), records.commitCount()

	for name, args := range map[string]string{
		"misspelled rows": `{"direction_id":"dir-legacy","table":{"columns":["a"],"rowz":[["y"]]}}`,
		"wrong type":      `{"direction_id":"dir-legacy","table":{"columns":"a"}}`,
		"metric target":   `{"direction_id":"dir-legacy","metrics":[{"id":"m1","title":"M","target":"80"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			wantOKRCode(t, run(args), okrCodeInvalidArgument)
			if after := mustMetricsRecord(t, store); !bytes.Equal(after, before) || records.commitCount() != commits {
				t.Fatalf("rejected save changed the stored record: %s", after)
			}
		})
	}
}

func TestOptionalNullableRejectsTrailingData(t *testing.T) {
	var table optionalNullable[plainTable]
	wantOKRCode(t, table.UnmarshalJSON([]byte(`{"columns":["a"],"rows":[]} {}`)), okrCodeInvalidArgument)
	wantOKRCode(t, table.UnmarshalJSON([]byte(`{"columns":["a"],"rows":[]}]`)), okrCodeInvalidArgument)
	if err := table.UnmarshalJSON([]byte(`{"columns":["a"],"rows":[["x"]]}`)); err != nil {
		t.Fatal(err)
	}
}

func mustMetricsRecord(t *testing.T, store *okrStore) []byte {
	t.Helper()
	record, err := store.get(t.Context(), directionMetricsCollection, metricsMainKey("dir-legacy"))
	if err != nil || record == nil {
		t.Fatalf("metrics record = %v err = %v", record, err)
	}
	return record.Data
}

// ---- legacy observation admission ----

func TestLegacyObservationAdmission(t *testing.T) {
	for name, tc := range map[string]struct {
		observation map[string]any
		rejected    bool
	}{
		"invalid quality does not hide a missing value": {
			observation: map[string]any{"quality": "invalid", "measured_at": "2026-12-21T12:00:00Z"}, rejected: true,
		},
		"neither time nor order": {
			observation: map[string]any{"value": 1}, rejected: true,
		},
		"zero time and no order": {
			observation: map[string]any{"value": 1, "measured_at": "0001-01-01T00:00:00Z"}, rejected: true,
		},
		"invalid reading with a value is left out, placed or not": {
			observation: map[string]any{"value": 1, "quality": "invalid"},
		},
		"order alone is enough": {
			observation: map[string]any{"value": 0, "mainline_order": 0},
		},
	} {
		t.Run(name, func(t *testing.T) {
			records, store, _, _ := newTestStore(t)
			seedEligibleLegacy(t, records, "dir-legacy", "tenure-legacy", "cycle-legacy")
			tc.observation["id"], tc.observation["series_id"] = "obs-case", "primary"
			if _, err := records.Commit(t.Context(), modapi.RecordCommitRequest{Ops: []modapi.RecordOperation{
				seedOpWithData(okrObservationCollection, "obs-case",
					okrObservationPrefix("dir-legacy", "tenure-legacy", "cycle-legacy"), mustMarshal(t, tc.observation)),
			}}); err != nil {
				t.Fatal(err)
			}
			_, err := store.ensureLegacyImport(t.Context(), "dir-legacy")
			if !tc.rejected {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			wantOKRCode(t, err, okrCodeUnavailable)
			for _, key := range []string{okrImportKey("dir-legacy"), okrMainKey("dir-legacy")} {
				if record, _ := store.get(t.Context(), directionOKRCollection, key); record != nil {
					t.Fatalf("rejected import left %q behind", key)
				}
			}
		})
	}
}

// ---- the flight owner reads the receipt again ----

// afterReceiptMiss runs hook once, after a receipt read has already returned "not found" to its caller.
type afterReceiptMiss struct {
	modapi.RecordsPort
	hook func()
}

func (r *afterReceiptMiss) Get(ctx context.Context, query modapi.RecordGetQuery) (modapi.RecordGetResult, error) {
	result, err := r.RecordsPort.Get(ctx, query)
	if hook := r.hook; hook != nil && len(query.Keys) == 1 && query.Keys[0] == okrKey(okrImportKey("dir-legacy")) {
		r.hook = nil
		hook()
	}
	return result, err
}

func TestFlightOwnerReusesReceiptFromAnEarlierFlight(t *testing.T) {
	records, store, _, _ := newTestStore(t)
	seedEligibleLegacy(t, records, "dir-legacy", "tenure-legacy", "cycle-legacy")
	seeded := records.commitCount()

	// The outer call misses the receipt; a whole earlier flight then imports and ends before the outer call opens its
	// own flight.
	var earlier *legacyImport
	store.records = &afterReceiptMiss{RecordsPort: records, hook: func() {
		var err error
		if earlier, err = store.ensureLegacyImport(t.Context(), "dir-legacy"); err != nil {
			t.Errorf("earlier flight: %v", err)
		}
	}}
	receipt, err := store.ensureLegacyImport(t.Context(), "dir-legacy")
	if err != nil {
		t.Fatal(err)
	}
	if got := records.commitCount() - seeded; got != 1 {
		t.Fatalf("import commit attempts = %d, want exactly 1", got)
	}
	if earlier == nil || receipt.SourceDigest != earlier.SourceDigest || !receipt.ImportedAt.Equal(earlier.ImportedAt) {
		t.Fatalf("receipt = %+v, want the earlier flight's %+v", receipt, earlier)
	}
}

// ---- scans stop at the batch ceiling ----

// endlessObservations serves an unlimited observation collection page by page. Only a scan that stops itself ends.
type endlessObservations struct {
	modapi.RecordsPort
	t       *testing.T
	padding int
	maximum int
	pages   int
	rows    int
}

func (r *endlessObservations) Scan(ctx context.Context, query modapi.RecordScanQuery) (modapi.RecordScanResult, error) {
	// A one-record scan only reads the collection head.
	if query.Collection != okrObservationCollection || query.Limit == 1 {
		return r.RecordsPort.Scan(ctx, query)
	}
	r.pages++
	if r.pages > r.maximum {
		r.t.Fatalf("the scan read more than %d pages", r.maximum)
	}
	result := modapi.RecordScanResult{HasMore: true, NextCursor: fmt.Sprintf("page-%d", r.pages)}
	for range query.Limit {
		r.rows++
		id := fmt.Sprintf("obs-%08d", r.rows)
		data := fmt.Appendf(nil, `{"id":%q,"series_id":"primary","value":1,"mainline_order":%d%s}`,
			id, r.rows, strings.Repeat(" ", r.padding))
		result.Records = append(result.Records, modapi.StorageRecord{
			Key: okrKey(id), SortKey: append(append([]byte(nil), query.Lower...), id...), Data: data,
		})
	}
	return result, nil
}

func TestImportScansStopAtTheBatchCeiling(t *testing.T) {
	// Each direction already spends at least one operation elsewhere, so the last page that would fit is refused.
	const opPages = importMaxOps / modapi.RecordScanLimit
	seed := func(t *testing.T, padding, maximum int) (*commitCountRecords, *okrStore, *endlessObservations) {
		records, store, _, _ := newTestStore(t)
		seedEligibleLegacy(t, records, "dir-legacy", "tenure-legacy", "cycle-legacy")
		endless := &endlessObservations{RecordsPort: records, t: t, padding: padding, maximum: maximum}
		store.records = endless
		return records, store, endless
	}

	t.Run("mapping counts every operation", func(t *testing.T) {
		_, store, endless := seed(t, 0, opPages)
		winner, _, err := store.selectLegacySource(t.Context(), "dir-legacy")
		if err != nil {
			t.Fatal(err)
		}
		snapshot, _, err := store.cycleSnapshot(t.Context(), "dir-legacy", winner.tenure, winner.cycleID)
		if err != nil {
			t.Fatal(err)
		}
		batch := &importBatch{}
		if err := batch.add(directionOKRCollection, okrMainKey("dir-legacy"), nil, directionOKR{}, okrMainRecordMaxBytes); err != nil {
			t.Fatal(err)
		}
		_, err = store.mapLegacyMetrics(t.Context(), "dir-legacy", winner, snapshot, batch)
		wantOKRCode(t, err, okrCodeTooLarge)
		if endless.pages != opPages || len(batch.ops) != importMaxOps {
			t.Fatalf("stopped after %d pages with %d operations", endless.pages, len(batch.ops))
		}
		total := 0
		for _, op := range batch.ops {
			total += len(op.Data) + len(op.Key) + len(op.SortKey)
		}
		if charged := batch.budget.bytes; charged <= total || charged > total+1024 {
			t.Fatalf("charged %d bytes for %d bytes of operations plus the refused one", charged, total)
		}
	})

	for name, tc := range map[string]struct{ padding, pages int }{
		"first import stops on record count": {padding: 0, pages: opPages},
		// 256 rows of 1 MiB pass 64 MiB inside the first page.
		"first import stops on bytes": {padding: 1 << 20, pages: 1},
	} {
		t.Run(name, func(t *testing.T) {
			records, store, endless := seed(t, tc.padding, tc.pages)
			seeded := records.commitCount()
			_, err := store.ensureLegacyImport(t.Context(), "dir-legacy")
			wantOKRCode(t, err, okrCodeTooLarge)
			if endless.pages != tc.pages || records.commitCount() != seeded {
				t.Fatalf("pages = %d, commits = %d", endless.pages, records.commitCount()-seeded)
			}
		})
	}
}

// Streaming must not drop a record: a change to any selected legacy record changes the digest.
func TestLegacyDigestCoversEveryField(t *testing.T) {
	records, store, _, _ := newTestStore(t)
	seedEligibleLegacy(t, records, "dir-legacy", "tenure-legacy", "cycle-legacy")
	digest := func() string {
		value, err := store.computeLegacyDigest(t.Context(), "dir-legacy", "tenure-legacy", "cycle-legacy")
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	before := digest()
	if again := digest(); again != before {
		t.Fatalf("digest is not deterministic: %s then %s", before, again)
	}
	for _, collection := range []string{okrStateCollection, okrObservationCollection, okrEvidenceCollection} {
		for key, record := range records.collections[collection] {
			changed := record
			changed.Data = append(bytes.Clone(record.Data), ' ')
			records.collections[collection][key] = changed
			if digest() == before {
				t.Errorf("changing %s %q does not change the digest", collection, key)
			}
			records.collections[collection][key] = record
		}
	}
}

// ---- an oversized legacy side never blocks an imported direction ----

func TestImportedDirectionStaysReadableWhenLegacyOutgrowsTheDigestBudget(t *testing.T) {
	records, store, _, _ := newTestStore(t)
	seedEligibleLegacy(t, records, "dir-legacy", "tenure-legacy", "cycle-legacy")
	if _, err := store.ensureLegacyImport(t.Context(), "dir-legacy"); err != nil {
		t.Fatal(err)
	}
	okrBefore, _, err := store.loadOKR(t.Context(), "dir-legacy")
	if err != nil {
		t.Fatal(err)
	}
	// The downgraded version writes one reading, which moves the collection head, and the scan finds far more.
	reading := okrwire.Observation{ID: "obs-new", SeriesID: "primary", Value: 1, MeasuredAt: time.Now()}
	if _, err := records.Commit(t.Context(), modapi.RecordCommitRequest{Ops: []modapi.RecordOperation{
		seedOpWithData(okrObservationCollection, "obs-new",
			okrObservationPrefix("dir-legacy", "tenure-legacy", "cycle-legacy"), mustMarshal(t, reading)),
	}}); err != nil {
		t.Fatal(err)
	}
	store.records = &endlessObservations{RecordsPort: records, t: t, maximum: importMaxOps / modapi.RecordScanLimit}

	out, err := store.getOKR(t.Context(), okrGetInput{DirectionID: "dir-legacy"})
	if err != nil {
		t.Fatalf("an imported direction must stay readable: %v", err)
	}
	response := out.(okrGetResponse)
	if !response.LegacyChanged || response.OKR == nil || response.Metrics == nil {
		t.Fatalf("response = %+v", response)
	}
	if string(mustMarshal(t, response.OKR)) != string(mustMarshal(t, okrBefore)) {
		t.Fatalf("change detection altered the new record: %+v", response.OKR)
	}

	// Any other read failure still surfaces.
	records.failUnavailable = true
	if _, err := store.legacyChanged(t.Context(), "dir-legacy"); err == nil {
		t.Fatal("an unavailable store must not be reported as a legacy change")
	}
}
