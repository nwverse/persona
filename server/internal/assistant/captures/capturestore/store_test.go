package capturestore_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nwverse/persona/server/internal/assistant/captures/capturestore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/captureswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

// TestMain gives this package an isolated database so concurrent server test lanes do not share state.
func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

func openTestDB(t testing.TB) *db.DB {
	t.Helper()
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip(dbtest.Env + " not set")
	}
	d, err := db.Open(context.Background(), url, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	if err := d.TruncateForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	return d
}

// TestStoreSatisfiesPort pins capturestore.Store to the neutral captureswire ports.
func TestStoreSatisfiesPort(t *testing.T) {
	var _ captureswire.Store = (*capturestore.Store)(nil)
	var _ captureswire.Reader = (*capturestore.Store)(nil)
	var _ captureswire.Writer = (*capturestore.Store)(nil)
	if st := capturestore.New(&db.DB{}); st == nil {
		t.Fatal("New returned nil")
	}
}

// TestStoreZeroAndNilFailClosed verifies that nil, zero, and detached Store handles fail closed
// with db.ErrNilExecutor across every capture method instead of panicking.
func TestStoreZeroAndNilFailClosed(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		store *capturestore.Store
	}{
		{"nil_store", nil},
		{"zero_store", &capturestore.Store{}},
		{"nil_db", capturestore.New(nil)},
		{"detached_db", capturestore.New(&db.DB{})},
		{"nil_exec", capturestore.NewWithExecutor(nil)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := tc.store.InsertCapture(ctx, captureswire.Capture{ID: "cap_1", ClientID: "c1"}); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("InsertCapture() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.Captures(ctx, captureswire.Filter{}); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("Captures() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.CapturesToSort(ctx, 3, 10); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("CapturesToSort() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.SetCaptureResult(ctx, "cap_1", assistantwire.CaptureSorted, nil, nil, "", true); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("SetCaptureResult() err = %v, want ErrNilExecutor", err)
			}
		})
	}
}

type fakeRow struct {
	vals []any
	err  error
}

func (r fakeRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != len(r.vals) {
		return fmt.Errorf("scan arity mismatch: got %d dests, want %d", len(dest), len(r.vals))
	}
	for i := range dest {
		reflect.ValueOf(dest[i]).Elem().Set(reflect.ValueOf(r.vals[i]))
	}
	return nil
}

type fakeRows struct {
	rows [][]any
	idx  int
	err  error
}

func (r *fakeRows) Close()                                       {}
func (r *fakeRows) Err() error                                   { return r.err }
func (r *fakeRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *fakeRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *fakeRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}
func (r *fakeRows) Scan(dest ...any) error {
	return fakeRow{vals: r.rows[r.idx-1]}.Scan(dest...)
}
func (r *fakeRows) Values() ([]any, error) { return r.rows[r.idx-1], nil }
func (r *fakeRows) RawValues() [][]byte    { return nil }
func (r *fakeRows) Conn() *pgx.Conn        { return nil }

type recordingExecutor struct {
	execSQL      string
	execArgs     []any
	execTag      pgconn.CommandTag
	execErr      error
	querySQL     string
	queryArgs    []any
	queryRows    pgx.Rows
	queryErr     error
	queryRowSQLs []string
	queryRowArgs [][]any
	queryRowRes  []pgx.Row
}

func (e *recordingExecutor) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	e.execSQL = sql
	e.execArgs = args
	return e.execTag, e.execErr
}

func (e *recordingExecutor) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	e.querySQL = sql
	e.queryArgs = args
	if e.queryErr != nil {
		return nil, e.queryErr
	}
	return e.queryRows, nil
}

func (e *recordingExecutor) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	e.queryRowSQLs = append(e.queryRowSQLs, sql)
	e.queryRowArgs = append(e.queryRowArgs, args)
	idx := len(e.queryRowSQLs) - 1
	if idx < len(e.queryRowRes) {
		return e.queryRowRes[idx]
	}
	return fakeRow{err: pgx.ErrNoRows}
}

func (e *recordingExecutor) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults { return nil }
func (e *recordingExecutor) Transaction(context.Context, func(pgx.Tx) error) error  { return nil }
func (e *recordingExecutor) TransactionContext(context.Context, func(context.Context, pgx.Tx) error) error {
	return nil
}
func (e *recordingExecutor) ReadSnapshot(context.Context, func(pgx.Tx) error) error { return nil }

func sampleRowValues() ([]any, captureswire.Capture) {
	created := time.Date(2026, 12, 19, 9, 30, 0, 0, time.UTC)
	updated := created.Add(2 * time.Hour)
	sortRaw := []byte(`{"track":"qa-plain","title":"Reading list","auto_file":true}`)
	filedRaw := []byte(`{"kind":"space_file","track":"qa-plain","ref":"inbox/reading.md"}`)
	want := captureswire.Capture{
		ID:        captureswire.CaptureID("cap_0123456789abcdef"),
		ClientID:  captureswire.ClientID("device-client-0001"),
		CreatedAt: created,
		Source:    assistantwire.CaptureSource(assistantwire.CaptureSourceShareIOS),
		Kind:      assistantwire.CaptureKindURL,
		Text:      "a placeholder note with <chars>",
		URL:       "https://example.com/qa",
		SpaceHint: captureswire.SpaceSlug("qa-plain"),
		Status:    assistantwire.CaptureSorted,
		Sort:      sortRaw,
		FiledTo:   filedRaw,
		Attempts:  3,
		Error:     captureswire.ErrorText("model unavailable"),
		UpdatedAt: updated,
	}
	vals := []any{
		string(want.ID), string(want.ClientID), want.CreatedAt, string(want.Source), string(want.Kind),
		want.Text, want.URL, string(want.SpaceHint), string(want.Status), sortRaw, filedRaw,
		want.Attempts, string(want.Error), want.UpdatedAt,
	}
	return vals, want
}

// TestStoreContractMappingAndArgs verifies pure (Postgres-free) round-trip mapping for
// InsertCapture (including ON CONFLICT retry lookup), Captures filter argument shaping,
// CapturesToSort, and SetCaptureResult NULL-preserving JSON parameters.
func TestStoreContractMappingAndArgs(t *testing.T) {
	ctx := context.Background()
	vals, want := sampleRowValues()

	t.Run("insert_created_and_retry", func(t *testing.T) {
		ex := &recordingExecutor{queryRowRes: []pgx.Row{fakeRow{vals: vals}}}
		st := capturestore.NewWithExecutor(ex)
		got, created, err := st.InsertCapture(ctx, want)
		if err != nil || !created {
			t.Fatalf("InsertCapture() = (%+v, %v, %v), want created=true", got, created, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("InsertCapture() row mismatch:\n got %+v\nwant %+v", got, want)
		}
		if len(ex.queryRowSQLs) != 1 || !strings.Contains(ex.queryRowSQLs[0], "ON CONFLICT (client_id) DO NOTHING") {
			t.Fatalf("unexpected insert SQL: %v", ex.queryRowSQLs)
		}

		// Conflict retry: INSERT returns pgx.ErrNoRows, fallback SELECT returns existing row with created=false.
		exRetry := &recordingExecutor{queryRowRes: []pgx.Row{fakeRow{err: pgx.ErrNoRows}, fakeRow{vals: vals}}}
		stRetry := capturestore.NewWithExecutor(exRetry)
		got, created, err = stRetry.InsertCapture(ctx, want)
		if err != nil || created {
			t.Fatalf("InsertCapture(retry) = (%+v, %v, %v), want created=false", got, created, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("InsertCapture(retry) row mismatch:\n got %+v\nwant %+v", got, want)
		}
		if len(exRetry.queryRowSQLs) != 2 || !strings.Contains(exRetry.queryRowSQLs[1], "WHERE client_id = $1") {
			t.Fatalf("unexpected retry SQL sequence: %v", exRetry.queryRowSQLs)
		}
	})

	t.Run("captures_filter_and_defaults", func(t *testing.T) {
		since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		beforeAt := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
		ex := &recordingExecutor{queryRows: &fakeRows{rows: [][]any{vals}}}
		st := capturestore.NewWithExecutor(ex)

		rows, err := st.Captures(ctx, captureswire.Filter{
			Statuses:     []assistantwire.CaptureStatus{assistantwire.CaptureNew, assistantwire.CaptureSorted},
			UpdatedSince: since,
			Before:       captureswire.Position{CreatedAt: beforeAt, ID: "cap_cursor"},
			Limit:        42,
		})
		if err != nil || len(rows) != 1 || !reflect.DeepEqual(rows[0], want) {
			t.Fatalf("Captures() = (%+v, %v), want [%+v]", rows, err, want)
		}
		if !reflect.DeepEqual(ex.queryArgs[0], []string{"new", "sorted"}) {
			t.Errorf("statuses arg = %#v, want [new sorted]", ex.queryArgs[0])
		}
		if ex.queryArgs[2] != 42 {
			t.Errorf("limit arg = %v, want 42", ex.queryArgs[2])
		}
		gotBefore, ok := ex.queryArgs[3].(*time.Time)
		if !ok || gotBefore == nil || !gotBefore.Equal(beforeAt) {
			t.Errorf("beforeAt arg = %#v, want %v", ex.queryArgs[3], beforeAt)
		}
		if ex.queryArgs[4] != "cap_cursor" {
			t.Errorf("beforeID arg = %#v, want cap_cursor", ex.queryArgs[4])
		}

		// Zero filter: default limit 200, non-nil empty status slice, nil beforeAt.
		exDefault := &recordingExecutor{queryRows: &fakeRows{}}
		if _, err := capturestore.NewWithExecutor(exDefault).Captures(ctx, captureswire.Filter{}); err != nil {
			t.Fatalf("Captures(zero) err = %v", err)
		}
		gotStatuses, ok := exDefault.queryArgs[0].([]string)
		if !ok || gotStatuses == nil || len(gotStatuses) != 0 {
			t.Errorf("zero filter statuses = %#v, want non-nil empty []string", exDefault.queryArgs[0])
		}
		if exDefault.queryArgs[2] != 200 {
			t.Errorf("zero filter limit = %v, want 200", exDefault.queryArgs[2])
		}
		if gotBefore, ok := exDefault.queryArgs[3].(*time.Time); !ok || gotBefore != nil {
			t.Errorf("zero filter beforeAt = %#v, want (*time.Time)(nil)", exDefault.queryArgs[3])
		}
	})

	t.Run("set_capture_result_null_json_and_affected", func(t *testing.T) {
		ex := &recordingExecutor{execTag: pgconn.NewCommandTag("UPDATE 1")}
		st := capturestore.NewWithExecutor(ex)
		changed, err := st.SetCaptureResult(ctx, "cap_1", assistantwire.CaptureSorted, nil, []byte(`{"ok":true}`), "retry", true)
		if err != nil || !changed {
			t.Fatalf("SetCaptureResult() = (%v, %v), want (true, nil)", changed, err)
		}
		if ex.execArgs[0] != "cap_1" || ex.execArgs[1] != "sorted" {
			t.Errorf("id/status args = %v/%v", ex.execArgs[0], ex.execArgs[1])
		}
		if ex.execArgs[2] != nil {
			t.Errorf("nil sort must pass nil for coalesce, got %#v", ex.execArgs[2])
		}
		if ex.execArgs[3] != `{"ok":true}` {
			t.Errorf("non-nil filedTo = %#v, want JSON string", ex.execArgs[3])
		}
		if ex.execArgs[4] != "retry" || ex.execArgs[5] != true {
			t.Errorf("errText/tried = %v/%v", ex.execArgs[4], ex.execArgs[5])
		}

		// Empty (non-nil) byte slice stays non-nil, and 0 rows affected reports changed=false.
		exEmpty := &recordingExecutor{execTag: pgconn.NewCommandTag("UPDATE 0")}
		changed, err = capturestore.NewWithExecutor(exEmpty).SetCaptureResult(ctx, "cap_1", assistantwire.CaptureFiled, []byte{}, nil, "", false)
		if err != nil || changed {
			t.Fatalf("SetCaptureResult(0 rows) = (%v, %v), want (false, nil)", changed, err)
		}
		if exEmpty.execArgs[2] != "" {
			t.Errorf("empty non-nil sort = %#v, want empty string", exEmpty.execArgs[2])
		}
		if exEmpty.execArgs[3] != nil {
			t.Errorf("nil filedTo = %#v, want nil", exEmpty.execArgs[3])
		}
	})
}

// Quick capture (#13502): one capture per client id, so a device's retry is delivered once; the work loop takes up new
// ones and sorted ones still to be filed, and never overwrites a status it does not own.
func TestCaptures(t *testing.T) {
	d, ctx := openTestDB(t), context.Background()
	st := capturestore.New(d)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	first, created, err := st.InsertCapture(ctx, captureswire.Capture{
		ID: "cap_qa1", ClientID: "qa-client-1", Source: "watch", Kind: assistantwire.CaptureKindText, Text: "qa: a placeholder note",
	})
	must(err)
	if !created || first.ID != "cap_qa1" || first.Status != assistantwire.CaptureNew || string(first.Sort) != "{}" || first.Attempts != 0 {
		t.Fatalf("first = %+v, created %v", first, created)
	}
	again, created, err := st.InsertCapture(ctx, captureswire.Capture{
		ID: "cap_qa2", ClientID: "qa-client-1", Source: "watch", Kind: assistantwire.CaptureKindText, Text: "qa: the retry",
	})
	must(err)
	if created || again.ID != "cap_qa1" || again.Text != "qa: a placeholder note" {
		t.Fatalf("a retry = %+v, created %v: the first capture, once", again, created)
	}
	_, _, err = st.InsertCapture(ctx, captureswire.Capture{
		ID: "cap_qa3", ClientID: "qa-client-3", Source: "web", Kind: assistantwire.CaptureKindURL, URL: "https://example.com/qa",
	})
	must(err)

	todo, err := st.CapturesToSort(ctx, 3, 10)
	must(err)
	if len(todo) != 2 || todo[0].ID != "cap_qa1" || todo[1].ID != "cap_qa3" {
		t.Fatalf("to sort = %+v", todo)
	}
	// Sorted to be filed on its own: still taken up until it is filed.
	changed, err := st.SetCaptureResult(ctx, "cap_qa1", assistantwire.CaptureSorted, []byte(`{"track":"qa-plain","auto_file":true}`), nil, "qa: node offline", true)
	must(err)
	// Sorted and left for the user: no longer taken up.
	_, err = st.SetCaptureResult(ctx, "cap_qa3", assistantwire.CaptureSorted, []byte(`{"track":"qa-plain","confidence":0.4}`), nil, "", true)
	must(err)
	if !changed {
		t.Fatal("a new capture's result was not kept")
	}
	todo, err = st.CapturesToSort(ctx, 3, 10)
	must(err)
	if len(todo) != 1 || todo[0].ID != "cap_qa1" || todo[0].Attempts != 1 || todo[0].Error != "qa: node offline" {
		t.Fatalf("to sort after one try = %+v", todo)
	}
	// A newer new capture comes ahead of an older one waiting to be filed, which counts no try while it waits.
	_, _, err = st.InsertCapture(ctx, captureswire.Capture{
		ID: "cap_qa4", ClientID: "qa-client-4", Source: "web", Kind: assistantwire.CaptureKindText, Text: "qa: a later note",
	})
	must(err)
	if todo, err = st.CapturesToSort(ctx, 3, 1); err != nil || len(todo) != 1 || todo[0].ID != "cap_qa4" {
		t.Fatalf("a batch of one = %+v, %v: the new capture first", todo, err)
	}
	_, err = st.SetCaptureResult(ctx, "cap_qa4", assistantwire.CaptureSorted, []byte(`{"track":"qa-plain","confidence":0.4}`), nil, "", true)
	must(err)
	if todo, err = st.CapturesToSort(ctx, 1, 10); err != nil || len(todo) != 0 {
		t.Fatalf("past its tries = %+v, %v", todo, err)
	}
	_, err = st.SetCaptureResult(ctx, "cap_qa1", assistantwire.CaptureFiled, nil, []byte(`{"kind":"space_file","ref":"inbox/qa.md"}`), "", false)
	must(err)
	got, err := st.Captures(ctx, captureswire.Filter{Statuses: []assistantwire.CaptureStatus{assistantwire.CaptureFiled}})
	must(err)
	if len(got) != 1 || got[0].ID != "cap_qa1" || string(got[0].FiledTo) == "{}" || string(got[0].Sort) == "{}" || got[0].Error != "" {
		t.Fatalf("filed = %+v", got)
	}
	// A filed capture is the loop's no more.
	if changed, err := st.SetCaptureResult(ctx, "cap_qa1", assistantwire.CaptureSorted, nil, nil, "", true); err != nil || changed {
		t.Fatalf("a filed capture changed: %v, %v", changed, err)
	}
	all, err := st.Captures(ctx, captureswire.Filter{})
	must(err)
	if len(all) != 3 {
		t.Fatalf("all = %+v", all)
	}
	if later, err := st.Captures(ctx, captureswire.Filter{UpdatedSince: time.Now().Add(time.Hour)}); err != nil || len(later) != 0 {
		t.Fatalf("changed in the future = %+v, %v", later, err)
	}
}

// Paging by position reaches every capture once, also when several share an instant and when new ones arrive meanwhile.
func TestCapturesPageBeforeAPosition(t *testing.T) {
	d, ctx := openTestDB(t), context.Background() // the cleanup runs after t.Context ends
	st := capturestore.New(d)
	execHandle := db.NewExecutor(d)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := execHandle.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`DELETE FROM assistant_captures`)
	t.Cleanup(func() { exec(`DELETE FROM assistant_captures`) })
	const total = 205
	exec(`INSERT INTO assistant_captures (id, client_id, source, kind, text, created_at)
		SELECT 'cap_page' || lpad(i::text, 4, '0'), 'page-client-' || i, 'web', 'text', 'note',
			timestamptz '2026-12-01 08:00:00.123456Z' + (i / 4) * interval '1 microsecond' FROM generate_series(1, $1) i`, total)

	seen := map[captureswire.CaptureID]bool{}
	var last captureswire.Capture
	for page := 0; ; page++ {
		rows, err := st.Captures(ctx, captureswire.Filter{
			Limit:  10,
			Before: captureswire.Position{CreatedAt: last.CreatedAt, ID: last.ID},
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if seen[row.ID] {
				t.Fatalf("page %d repeats %s", page, row.ID)
			}
			seen[row.ID] = true
			last = row
		}
		if len(rows) < 10 {
			break
		}
		exec(`INSERT INTO assistant_captures (id, client_id, source, kind, text) VALUES ($1, $1, 'web', 'text', 'newer')`,
			fmt.Sprintf("cap_newer%04d", page))
	}
	if len(seen) != total {
		t.Fatalf("read %d captures, want %d", len(seen), total)
	}
}
