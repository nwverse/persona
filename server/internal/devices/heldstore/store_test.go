package heldstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

// TestMain gives this package an isolated database so concurrent server test lanes do not share state.
func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

func connectTestDB(t testing.TB) *db.DB {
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
	return d
}

// openHeld opens the test database with held_operations empty.
func openHeld(t *testing.T) *Store {
	t.Helper()
	d := connectTestDB(t)
	if err := d.TruncateForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	s := NewFromDB(d)
	if _, err := db.NewExecutor(d).Exec(context.Background(), `DELETE FROM held_operations`); err != nil {
		t.Fatal(err)
	}
	return s
}

func jsonEqual(t *testing.T, a, b string) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal([]byte(a), &x); err != nil {
		t.Fatalf("unmarshal %s: %v", a, err)
	}
	if err := json.Unmarshal([]byte(b), &y); err != nil {
		t.Fatalf("unmarshal %s: %v", b, err)
	}
	return fmt.Sprint(x) == fmt.Sprint(y)
}

type heldStoreContract interface {
	HoldOperation(ctx context.Context, op HeldOperation) (HeldOperation, bool, error)
	HeldOperationOf(ctx context.Context, kind, machine, session, opID string) (HeldOperation, bool, error)
	HeldOperations(ctx context.Context, kind string) ([]HeldOperation, error)
	RecoverHeldOperations(ctx context.Context, kind string) (int64, error)
	ClaimHeldOperation(ctx context.Context, seq int64, at time.Time) (HeldOperation, bool, error)
	SettleHeldOperation(ctx context.Context, seq int64, from, state, failure, reason string) (bool, error)
	SettleHeldTry(ctx context.Context, seq int64, attempts int, state, failure, reason string) (bool, error)
	DeleteHeldTry(ctx context.Context, seq int64, attempts int) (bool, error)
	RetryHeldOperation(ctx context.Context, seq int64, at time.Time) (ok, check bool, err error)
	RenewHeldOperation(ctx context.Context, seq int64, at time.Time) (bool, error)
	DeleteHeldOperation(ctx context.Context, seq int64, states ...string) (bool, error)
	DeleteUnsureHeld(ctx context.Context, kind, machine, session, opID string) (bool, error)
}

var _ heldStoreContract = (*Store)(nil)

type heldStoreProvider struct{ s *Store }

func (p heldStoreProvider) HeldStoreHandle() *Store { return p.s }

type embeddedDBWrapper struct{ *db.DB }

type stubHeldStore struct{}

func (*stubHeldStore) HoldOperation(context.Context, HeldOperation) (HeldOperation, bool, error) {
	return HeldOperation{}, false, nil
}
func (*stubHeldStore) HeldOperationOf(context.Context, string, string, string, string) (HeldOperation, bool, error) {
	return HeldOperation{}, false, nil
}
func (*stubHeldStore) HeldOperations(context.Context, string) ([]HeldOperation, error) {
	return nil, nil
}
func (*stubHeldStore) RecoverHeldOperations(context.Context, string) (int64, error) { return 0, nil }
func (*stubHeldStore) ClaimHeldOperation(context.Context, int64, time.Time) (HeldOperation, bool, error) {
	return HeldOperation{}, false, nil
}
func (*stubHeldStore) SettleHeldOperation(context.Context, int64, string, string, string, string) (bool, error) {
	return false, nil
}
func (*stubHeldStore) SettleHeldTry(context.Context, int64, int, string, string, string) (bool, error) {
	return false, nil
}
func (*stubHeldStore) DeleteHeldTry(context.Context, int64, int) (bool, error) { return false, nil }
func (*stubHeldStore) RetryHeldOperation(context.Context, int64, time.Time) (bool, bool, error) {
	return false, false, nil
}
func (*stubHeldStore) RenewHeldOperation(context.Context, int64, time.Time) (bool, error) {
	return false, nil
}
func (*stubHeldStore) DeleteHeldOperation(context.Context, int64, ...string) (bool, error) {
	return false, nil
}
func (*stubHeldStore) DeleteUnsureHeld(context.Context, string, string, string, string) (bool, error) {
	return false, nil
}

type stubExecutor struct{}

func (*stubExecutor) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, db.ErrNilExecutor
}
func (*stubExecutor) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, db.ErrNilExecutor
}
func (*stubExecutor) QueryRow(context.Context, string, ...any) pgx.Row {
	return errRow{err: db.ErrNilExecutor}
}
func (*stubExecutor) Transaction(context.Context, func(pgx.Tx) error) error {
	return db.ErrNilExecutor
}
func (*stubExecutor) TransactionContext(context.Context, func(context.Context, pgx.Tx) error) error {
	return db.ErrNilExecutor
}
func (*stubExecutor) ReadSnapshot(context.Context, func(pgx.Tx) error) error {
	return db.ErrNilExecutor
}
func (*stubExecutor) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults { return nil }

type errRow struct{ err error }

func (r errRow) Scan(...any) error { return r.err }

func TestStoreOfAndResolve(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  any
	}{
		{"nil", nil},
		{"typed_nil_store", (*Store)(nil)},
		{"typed_nil_db", (*db.DB)(nil)},
		{"typed_nil_sql_handle", (*db.SQLHandle)(nil)},
		{"typed_nil_executor", (*stubExecutor)(nil)},
		{"typed_nil_stub", (*stubHeldStore)(nil)},
		{"typed_nil_wrapper", (*embeddedDBWrapper)(nil)},
		{"wrapper_nil_db", &embeddedDBWrapper{}},
		{"unrelated", "unrelated"},
	} {
		t.Run("nil/"+tc.name, func(t *testing.T) {
			if got := StoreOf(tc.raw); got != nil {
				t.Fatalf("StoreOf(%s) = %v, want nil", tc.name, got)
			}
			if got := Resolve[heldStoreContract](tc.raw); got != nil {
				t.Fatalf("Resolve(%s) = %v, want nil", tc.name, got)
			}
		})
	}

	direct := NewFromDB(&db.DB{})
	if got := StoreOf(direct); got != direct {
		t.Fatalf("StoreOf(*Store) = %p, want %p", got, direct)
	}
	if got := Resolve[heldStoreContract](direct); got != direct {
		t.Fatalf("Resolve(*Store) = %p, want %p", got, direct)
	}
	if got := Resolve[heldStoreContract](&db.DB{}); got == nil {
		t.Fatal("Resolve(&db.DB{}) = nil, want adapted *Store")
	}
	h := db.NewExecutor(&db.DB{})
	if got := Resolve[heldStoreContract](h); got == nil {
		t.Fatal("Resolve(db.SQLHandle) = nil, want adapted *Store")
	}
	if got := Resolve[heldStoreContract](&h); got == nil {
		t.Fatal("Resolve(*db.SQLHandle) = nil, want adapted *Store")
	}
	if got := Resolve[heldStoreContract](&stubExecutor{}); got == nil {
		t.Fatal("Resolve(*stubExecutor) = nil, want adapted *Store")
	}
	if got := Resolve[heldStoreContract](heldStoreProvider{s: direct}); got != direct {
		t.Fatalf("Resolve(provider) = %p, want %p", got, direct)
	}
	if got := Resolve[heldStoreContract](&embeddedDBWrapper{DB: &db.DB{}}); got == nil {
		t.Fatal("Resolve(*embeddedDBWrapper) = nil, want adapted *Store")
	}
	custom := &stubHeldStore{}
	if got := Resolve[heldStoreContract](custom); got != custom {
		t.Fatalf("Resolve(custom stub) = %p, want %p", got, custom)
	}
}

func TestStoreZeroAndNilFailClosed(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	op := HeldOperation{
		Kind:      HeldKindMessage,
		OpID:      "op-1",
		MachineID: "mac",
		SessionID: "s1",
		Call:      json.RawMessage(`{}`),
		SentAt:    now,
	}

	var nilHandle *db.SQLHandle
	var nilExec *stubExecutor
	for _, tc := range []struct {
		name  string
		store *Store
	}{
		{"nil_store", nil},
		{"zero_store", &Store{}},
		{"nil_exec", New(nil)},
		{"typed_nil_sql_handle", New(nilHandle)},
		{"typed_nil_exec", New(nilExec)},
		{"zero_sql_handle", New(db.SQLHandle{})},
		{"nil_db", NewFromDB(nil)},
		{"detached_db", NewFromDB(&db.DB{})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := tc.store.HoldOperation(ctx, op); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("HoldOperation() err = %v, want ErrNilExecutor", err)
			}
			if _, _, err := tc.store.HeldOperationOf(ctx, HeldKindMessage, "mac", "s1", "op-1"); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("HeldOperationOf() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.HeldOperations(ctx, HeldKindMessage); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("HeldOperations() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.RecoverHeldOperations(ctx, HeldKindMessage); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("RecoverHeldOperations() err = %v, want ErrNilExecutor", err)
			}
			if _, _, err := tc.store.ClaimHeldOperation(ctx, 1, now); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("ClaimHeldOperation() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.SettleHeldOperation(ctx, 1, HeldWaiting, HeldFailed, HeldRefused, "no"); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("SettleHeldOperation() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.SettleHeldTry(ctx, 1, 1, HeldFailed, HeldUnclear, ""); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("SettleHeldTry() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.DeleteHeldTry(ctx, 1, 1); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("DeleteHeldTry() err = %v, want ErrNilExecutor", err)
			}
			if _, _, err := tc.store.RetryHeldOperation(ctx, 1, now); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("RetryHeldOperation() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.DeleteUnsureHeld(ctx, HeldKindMessage, "mac", "s1", "op-1"); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("DeleteUnsureHeld() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.RenewHeldOperation(ctx, 1, now); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("RenewHeldOperation() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.DeleteHeldOperation(ctx, 1); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("DeleteHeldOperation() err = %v, want ErrNilExecutor", err)
			}
			if _, err := tc.store.DeleteHeldOperation(ctx, 1, HeldFailed); !errors.Is(err, db.ErrNilExecutor) {
				t.Errorf("DeleteHeldOperation(states) err = %v, want ErrNilExecutor", err)
			}
		})
	}
}

func TestHeldOperationsKindCheckMatchesMigration(t *testing.T) {
	pattern := regexp.MustCompile(`(?is)CONSTRAINT\s+held_operations_kind_check\s+CHECK\s*\(\s*\w+\s+IN\s*\(([^)]*)\)\s*\)`)
	files, err := filepath.Glob(filepath.Join("..", "..", "db", "migrations", "manager", "*.sql"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no manager migrations found: %v", err)
	}
	var found [][]string
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range pattern.FindAllStringSubmatch(string(raw), -1) {
			var values []string
			for _, v := range regexp.MustCompile(`'((?:[^']|'')*)'`).FindAllStringSubmatch(m[1], -1) {
				values = append(values, strings.ReplaceAll(v[1], "''", "'"))
			}
			found = append(found, values)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d manager migrations add constraint held_operations_kind_check, want 1", len(found))
	}
	got := slices.Clone(found[0])
	want := []string{HeldKindMessage, HeldKindStart}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("held_operations_kind_check allows %q, heldstore defines %q", got, want)
	}
}

func TestHeldOperationKeepsSenderAndCannotRetryAfterSignOut(t *testing.T) {
	s, ctx := openHeld(t), context.Background()
	call := json.RawMessage(`{"caller":{"kind":"device","credential_id":"dev_sender"},"params":{"text":"hello"}}`)
	op, _, err := s.HoldOperation(ctx, HeldOperation{Kind: HeldKindMessage, OpID: "hello",
		MachineID: "mac", SessionID: "s1", Call: call, Lang: "en"})
	if err != nil || op.CredentialID != "dev_sender" {
		t.Fatalf("held operation: %+v, %v", op, err)
	}
	rows, err := s.HeldOperations(ctx, HeldKindMessage)
	if err != nil || len(rows) != 1 || rows[0].CredentialID != "dev_sender" || rows[0].Call != nil {
		t.Fatalf("held operation summaries: %+v, %v", rows, err)
	}
	if ok, err := s.SettleHeldOperation(ctx, op.Seq, HeldWaiting, HeldFailed, HeldSignedOut, ""); err != nil || !ok {
		t.Fatalf("fail signed-out message: %t, %v", ok, err)
	}
	if ok, _, err := s.RetryHeldOperation(ctx, op.Seq, time.Now()); err != nil || ok {
		t.Fatalf("retry signed-out message: %t, %v", ok, err)
	}
	if ok, err := s.DeleteHeldOperation(ctx, op.Seq, HeldFailed); err != nil || !ok {
		t.Fatalf("delete signed-out message: %t, %v", ok, err)
	}
}

// A held operation is kept once per kind, machine, session and op id, waiting, its call as it came; the list comes
// back in the order they were held.
func TestHeldOperationsKeptOnce(t *testing.T) {
	s, ctx := openHeld(t), context.Background()
	at := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	call := json.RawMessage(`{"machine_id":"mac","method":"session.send","params":{"session_id":"s1","client_msg_id":"m1","text":"hi"},"caller":{"kind":"device"}}`)
	op := HeldOperation{Kind: HeldKindMessage, OpID: "m1", MachineID: "mac", SessionID: "s1", Call: call, Lang: "en", SentAt: at}
	first, fresh, err := s.HoldOperation(ctx, op)
	if err != nil || !fresh {
		t.Fatalf("hold: %+v %v %v", first, fresh, err)
	}
	if first.Seq == 0 || first.State != HeldWaiting || first.Failure != "" || !first.SentAt.Equal(at) || !first.HeldAt.Equal(at) ||
		!first.TriedAt.IsZero() || first.Attempts != 0 || first.Lang != "en" {
		t.Fatalf("held %+v", first)
	}
	if !jsonEqual(t, string(first.Call), string(call)) {
		t.Fatalf("call %s, want %s", first.Call, call)
	}
	again, fresh, err := s.HoldOperation(ctx, op)
	if err != nil || fresh || again.Seq != first.Seq {
		t.Fatalf("again: %+v %v %v", again, fresh, err)
	}
	second, _, err := s.HoldOperation(ctx, HeldOperation{Kind: HeldKindMessage, OpID: "m1", MachineID: "mac", SessionID: "s2", Call: call})
	if err != nil {
		t.Fatal(err)
	}
	ops, err := s.HeldOperations(ctx, HeldKindMessage)
	if err != nil || len(ops) != 2 || ops[0].Seq != first.Seq || ops[1].Seq != second.Seq || ops[1].Seq <= ops[0].Seq {
		t.Fatalf("list %+v %v", ops, err)
	}
	if other, err := s.HeldOperations(ctx, "start"); err != nil || len(other) != 0 {
		t.Fatalf("another kind: %+v %v", other, err)
	}
}

// A try is claimed only from waiting; its outcome moves it only from being sent; Retry waits again with a new day;
// Delete drops it (only from the states given, when any); a restart fails as unclear what was left being sent.
func TestHeldOperationStates(t *testing.T) {
	s, ctx := openHeld(t), context.Background()
	at := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	hold := func(id string) int64 {
		t.Helper()
		op, _, err := s.HoldOperation(ctx, HeldOperation{Kind: HeldKindMessage, OpID: id, MachineID: "mac", SessionID: "s1",
			Call: json.RawMessage(`{}`), SentAt: at})
		if err != nil {
			t.Fatal(err)
		}
		return op.Seq
	}
	get := func(seq int64) HeldOperation {
		t.Helper()
		ops, err := s.HeldOperations(ctx, HeldKindMessage)
		if err != nil {
			t.Fatal(err)
		}
		for _, op := range ops {
			if op.Seq == seq {
				return op
			}
		}
		return HeldOperation{}
	}
	a, b, c := hold("a"), hold("b"), hold("c")

	tried := at.Add(time.Minute)
	if op, ok, err := s.ClaimHeldOperation(ctx, a, tried); !ok || err != nil || op.Attempts != 1 || !op.TriedAt.Equal(tried) ||
		op.State != HeldSending || string(op.Call) != "{}" {
		t.Fatalf("claim: %+v %v %v", op, ok, err)
	}
	if _, ok, _ := s.ClaimHeldOperation(ctx, a, tried); ok {
		t.Fatal("claimed twice")
	}
	if op := get(a); op.State != HeldSending || !op.TriedAt.Equal(tried) || op.Attempts != 1 {
		t.Fatalf("claimed %+v", op)
	}
	if ok, _ := s.SettleHeldOperation(ctx, b, HeldSending, HeldFailed, HeldRefused, "no"); ok {
		t.Fatal("settled one not being sent")
	}
	if ok, err := s.SettleHeldOperation(ctx, a, HeldSending, HeldFailed, HeldRefused, "a draft is in the way"); !ok || err != nil {
		t.Fatalf("settle: %v %v", ok, err)
	}
	if op := get(a); op.State != HeldFailed || op.Failure != HeldRefused || op.Error != "a draft is in the way" {
		t.Fatalf("settled %+v", op)
	}
	again := at.Add(time.Hour)
	if ok, _, err := s.RetryHeldOperation(ctx, a, again); !ok || err != nil {
		t.Fatalf("retry: %v %v", ok, err)
	}
	if op := get(a); op.State != HeldWaiting || op.Failure != "" || op.Error != "" || !op.HeldAt.Equal(again) || !op.SentAt.Equal(at) ||
		op.Attempts != 1 {
		t.Fatalf("retried %+v", op)
	}

	// b being sent (by another manager on the same database, in a switch-over): the owner's Retry and Delete leave it,
	// and so does a Retry of one that waits.
	if _, ok, _ := s.ClaimHeldOperation(ctx, b, tried); !ok {
		t.Fatal("claim b")
	}
	if ok, _, err := s.RetryHeldOperation(ctx, b, again); ok || err != nil {
		t.Fatalf("retried one being sent: %v %v", ok, err)
	}
	if ok, err := s.DeleteHeldOperation(ctx, b); ok || err != nil {
		t.Fatalf("deleted one being sent: %v %v", ok, err)
	}
	if op := get(b); op.State != HeldSending {
		t.Fatalf("b %+v", op)
	}
	if ok, _, _ := s.RetryHeldOperation(ctx, c, again); ok {
		t.Fatal("retried a waiting one")
	}
	if op, found, err := s.HeldOperationOf(ctx, HeldKindMessage, "mac", "s1", "b"); !found || err != nil || op.Seq != b || op.State != HeldSending {
		t.Fatalf("b by its key: %+v %v %v", op, found, err)
	}
	if _, found, err := s.HeldOperationOf(ctx, HeldKindMessage, "mac", "s2", "b"); found || err != nil {
		t.Fatalf("another session's b: %v %v", found, err)
	}
	// A repair or an owner's change over b's try touches only that try (its attempts), never a newer claim.
	if op := get(b); op.Attempts != 1 {
		t.Fatalf("b's attempts %d", op.Attempts)
	}
	if ok, err := s.SettleHeldTry(ctx, b, 2, HeldFailed, HeldUnclear, ""); ok || err != nil {
		t.Fatalf("settled another try: %v %v", ok, err)
	}
	if ok, err := s.DeleteHeldTry(ctx, b, 2); ok || err != nil {
		t.Fatalf("deleted another try: %v %v", ok, err)
	}
	if ok, err := s.SettleHeldTry(ctx, c, 0, HeldFailed, HeldUnclear, ""); ok || err != nil {
		t.Fatalf("settled a waiting one: %v %v", ok, err)
	}
	if op := get(b); op.State != HeldSending {
		t.Fatalf("b %+v", op)
	}
	// b being sent when the manager stopped: unclear at the next start; c waiting stays.
	if n, err := s.RecoverHeldOperations(ctx, HeldKindMessage); n != 1 || err != nil {
		t.Fatalf("recover: %d %v", n, err)
	}
	if op := get(b); op.State != HeldFailed || op.Failure != HeldUnclear {
		t.Fatalf("recovered %+v", op)
	}
	if op := get(c); op.State != HeldWaiting {
		t.Fatalf("c %+v", op)
	}

	renewed := at.Add(2 * time.Hour)
	if ok, err := s.RenewHeldOperation(ctx, c, renewed); !ok || err != nil {
		t.Fatalf("renew: %v %v", ok, err)
	}
	if op := get(c); op.State != HeldWaiting || !op.HeldAt.Equal(renewed) || !op.SentAt.Equal(at) {
		t.Fatalf("renewed %+v", op)
	}
	if ok, _ := s.RenewHeldOperation(ctx, b, renewed); ok {
		t.Fatal("renewed one that is not waiting")
	}
	if ok, _ := s.DeleteHeldOperation(ctx, c, HeldSending); ok {
		t.Fatal("deleted a waiting one as sent")
	}
	if ok, err := s.DeleteHeldOperation(ctx, c); !ok || err != nil {
		t.Fatalf("delete: %v %v", ok, err)
	}
	if ok, _ := s.DeleteHeldOperation(ctx, c); ok {
		t.Fatal("deleted twice")
	}
	if ok, _, _ := s.RetryHeldOperation(ctx, c, again); ok {
		t.Fatal("retried a deleted one")
	}
	if _, ok, _ := s.ClaimHeldOperation(ctx, a, tried); !ok {
		t.Fatal("claim a again")
	}
	if ok, err := s.SettleHeldTry(ctx, a, get(a).Attempts, HeldFailed, HeldUnclear, ""); !ok || err != nil {
		t.Fatalf("settle that try: %v %v", ok, err)
	}
	if op := get(a); op.State != HeldFailed || op.Failure != HeldUnclear {
		t.Fatalf("a settled %+v", op)
	}
	if ok, _, _ := s.RetryHeldOperation(ctx, a, again); !ok {
		t.Fatal("retry a")
	}
	if _, ok, _ := s.ClaimHeldOperation(ctx, a, tried); !ok {
		t.Fatal("claim a once more")
	}
	if ok, err := s.DeleteHeldTry(ctx, a, get(a).Attempts-1); ok || err != nil {
		t.Fatalf("deleted with an older try: %v %v", ok, err)
	}
	if ok, err := s.DeleteHeldTry(ctx, a, get(a).Attempts); !ok || err != nil {
		t.Fatalf("delete that try: %v %v", ok, err)
	}
	if ops, _ := s.HeldOperations(ctx, HeldKindMessage); len(ops) != 1 || ops[0].Seq != b {
		t.Fatalf("left %+v", ops)
	}
	if ok, err := s.DeleteHeldOperation(ctx, b, HeldFailed); !ok || err != nil { // b was found to have arrived
		t.Fatalf("delete b from failed: %v %v", ok, err)
	}
	if ops, _ := s.HeldOperations(ctx, HeldKindMessage); len(ops) != 0 {
		t.Fatalf("left %+v", ops)
	}
}

// A held message's row shows its words and how many pictures it has without its call being read (HeldOperations
// leaves the call out); a Retry of one whose try may have arrived keeps that mark while it waits, a refused one's
// does not; a hold the manager could not confirm is dropped only while it waits untried.
func TestHeldOperationsShownRetriedAndUnsure(t *testing.T) {
	s, ctx := openHeld(t), context.Background()
	at := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	hold := func(id string, call string) int64 {
		t.Helper()
		op, _, err := s.HoldOperation(ctx, HeldOperation{Kind: HeldKindMessage, OpID: id, MachineID: "mac", SessionID: "s1",
			Call: json.RawMessage(call), SentAt: at})
		if err != nil {
			t.Fatal(err)
		}
		return op.Seq
	}
	a := hold("a", `{"params":{"text":"hello","images":[{"data":"x"},{"data":"y"}]}}`)
	b := hold("b", `{"params":{"images":"not a list"}}`)
	ops, err := s.HeldOperations(ctx, HeldKindMessage)
	if err != nil || len(ops) != 2 {
		t.Fatalf("list %+v %v", ops, err)
	}
	if ops[0].Text != "hello" || ops[0].Images != 2 || ops[0].Call != nil || ops[1].Text != "" || ops[1].Images != 0 {
		t.Fatalf("shown %+v", ops)
	}
	if op, found, err := s.HeldOperationOf(ctx, HeldKindMessage, "mac", "s1", "a"); !found || err != nil || op.Call == nil || op.Images != 2 {
		t.Fatalf("by key %+v %v %v", op, found, err)
	}
	u := hold("u", `{}`)
	for seq, failure := range map[int64]string{a: HeldUnclear, b: HeldRefused, u: HeldUnconfirmed} {
		if _, ok, _ := s.ClaimHeldOperation(ctx, seq, at); !ok {
			t.Fatal("claim")
		}
		if ok, _ := s.SettleHeldOperation(ctx, seq, HeldSending, HeldFailed, failure, ""); !ok {
			t.Fatal("settle")
		}
	}
	if ok, check, err := s.RetryHeldOperation(ctx, a, at); !ok || !check || err != nil {
		t.Fatalf("retry unclear: %v %v %v", ok, check, err)
	}
	if ok, check, err := s.RetryHeldOperation(ctx, b, at); !ok || check || err != nil {
		t.Fatalf("retry refused: %v %v %v", ok, check, err)
	}
	// Left to the owner after it was looked for: a Retry sends it anyway, no mark.
	if ok, check, err := s.RetryHeldOperation(ctx, u, at); !ok || check || err != nil {
		t.Fatalf("retry unconfirmed: %v %v %v", ok, check, err)
	}
	if op, _, _ := s.HeldOperationOf(ctx, HeldKindMessage, "mac", "s1", "u"); op.State != HeldWaiting || op.Failure != "" {
		t.Fatalf("u retried %+v", op)
	}
	ops, _ = s.HeldOperations(ctx, HeldKindMessage)
	if ops[0].State != HeldWaiting || ops[0].Failure != HeldUnclear || ops[1].State != HeldWaiting || ops[1].Failure != "" {
		t.Fatalf("retried %+v", ops)
	}
	// Unsure holds: c waits untried (dropped); a waits but was tried (kept); none for another session.
	hold("c", `{}`)
	if ok, err := s.DeleteUnsureHeld(ctx, HeldKindMessage, "mac", "s1", "a"); ok || err != nil {
		t.Fatalf("dropped a tried one: %v %v", ok, err)
	}
	if ok, err := s.DeleteUnsureHeld(ctx, HeldKindMessage, "mac", "s2", "c"); ok || err != nil {
		t.Fatalf("dropped another session's: %v %v", ok, err)
	}
	if ok, err := s.DeleteUnsureHeld(ctx, HeldKindMessage, "mac", "s1", "c"); !ok || err != nil {
		t.Fatalf("unsure c: %v %v", ok, err)
	}
	if ops, _ := s.HeldOperations(ctx, HeldKindMessage); len(ops) != 3 {
		t.Fatalf("left %+v", ops)
	}
}

// Held new-Agent starts (#10674) reuse held_operations with kind="start" and session_id="", extracting prompt, image
// count, sender credential id (from caller or principal), and display meta without returning image payloads on list,
// and recovering interrupted sending rows as unclear on manager restart.
func TestHeldKindStartPersistenceAndRecovery(t *testing.T) {
	s, ctx := openHeld(t), context.Background()
	at := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	callA := json.RawMessage(`{
		"machine_id":"mac",
		"op_id":"11111111-1111-4111-8111-111111111111",
		"params":{"machine_id":"mac","cwd":"/work/app","launcher":"claude","prompt":"ship release","images":[{"mime":"image/png","data":"AAAA"},{"mime":"image/png","data":"BBBB"}]},
		"meta":{"cwd":"/work/app","launcher":"claude","model":"opus","todo_id":"todo-1"},
		"principal":{"id":"dev-phone","name":"Phone","role":"full"}
	}`)
	callB := json.RawMessage(`{
		"machine_id":"mac",
		"op_id":"22222222-2222-4222-8222-222222222222",
		"params":{"machine_id":"mac","cwd":"/work/lib","launcher":"codex","prompt":"run tests"},
		"meta":{"cwd":"/work/lib","launcher":"codex","work_session":true},
		"principal":{"id":"dev-fallback","role":"full"},
		"caller":{"kind":"device","credential_id":"dev-caller"}
	}`)
	a, fresh, err := s.HoldOperation(ctx, HeldOperation{
		Kind: HeldKindStart, OpID: "11111111-1111-4111-8111-111111111111", MachineID: "mac", SessionID: "",
		Call: callA, Lang: "en", SentAt: at,
	})
	if err != nil || !fresh {
		t.Fatalf("hold start A: %+v %v %v", a, fresh, err)
	}
	if a.Text != "ship release" || a.Images != 2 || a.CredentialID != "dev-phone" || len(a.Meta) == 0 {
		t.Fatalf("shown fields on insert: %+v", a)
	}
	b, fresh, err := s.HoldOperation(ctx, HeldOperation{
		Kind: HeldKindStart, OpID: "22222222-2222-4222-8222-222222222222", MachineID: "mac", SessionID: "",
		Call: callB, Lang: "ja", SentAt: at.Add(time.Minute),
	})
	if err != nil || !fresh {
		t.Fatalf("hold start B: %+v %v %v", b, fresh, err)
	}
	if b.CredentialID != "dev-caller" {
		t.Fatalf("caller credential_id must take precedence over principal.id: got %q", b.CredentialID)
	}
	// Duplicate op_id returns the existing row without inserting another.
	dup, fresh, err := s.HoldOperation(ctx, HeldOperation{
		Kind: HeldKindStart, OpID: "11111111-1111-4111-8111-111111111111", MachineID: "mac", SessionID: "",
		Call: callA, Lang: "en", SentAt: at,
	})
	if err != nil || fresh || dup.Seq != a.Seq {
		t.Fatalf("duplicate hold start: %+v %v %v", dup, fresh, err)
	}
	// Claim A (simulate mid-flight start when manager restarts) while B remains waiting.
	if _, ok, err := s.ClaimHeldOperation(ctx, a.Seq, at.Add(2*time.Minute)); err != nil || !ok {
		t.Fatalf("claim A: %v %v", ok, err)
	}
	// Unrelated HeldKindMessage recovery must not touch HeldKindStart rows.
	if n, err := s.RecoverHeldOperations(ctx, HeldKindMessage); err != nil || n != 0 {
		t.Fatalf("recover message kind touched starts: %d %v", n, err)
	}
	// Manager restart recovery for HeldKindStart marks A failed/unclear and keeps B waiting.
	if n, err := s.RecoverHeldOperations(ctx, HeldKindStart); err != nil || n != 1 {
		t.Fatalf("recover start kind: %d %v", n, err)
	}
	list, err := s.HeldOperations(ctx, HeldKindStart)
	if err != nil || len(list) != 2 {
		t.Fatalf("list starts: %+v %v", list, err)
	}
	if list[0].Seq != a.Seq || list[0].State != HeldFailed || list[0].Failure != HeldUnclear || list[0].Call != nil ||
		list[0].Text != "ship release" || list[0].Images != 2 || list[0].CredentialID != "dev-phone" {
		t.Fatalf("recovered A summary: %+v", list[0])
	}
	var metaA map[string]any
	if err := json.Unmarshal(list[0].Meta, &metaA); err != nil || metaA["cwd"] != "/work/app" || metaA["todo_id"] != "todo-1" {
		t.Fatalf("meta A: %s %v", list[0].Meta, err)
	}
	if list[1].Seq != b.Seq || list[1].State != HeldWaiting || list[1].Failure != "" || list[1].Call != nil ||
		list[1].Text != "run tests" || list[1].CredentialID != "dev-caller" {
		t.Fatalf("waiting B summary: %+v", list[1])
	}
}
