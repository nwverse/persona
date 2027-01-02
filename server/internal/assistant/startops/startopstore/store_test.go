package startopstore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// TestMain gives this package an isolated database so concurrent server test lanes do not share state.
func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

func openStore(t testing.TB) (*Store, db.SQLHandle) {
	t.Helper()
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip(dbtest.Env + " not set")
	}
	d, err := db.Open(t.Context(), url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	exec := db.NewExecutor(d)
	clear := func() {
		if _, err := exec.Exec(context.Background(), `TRUNCATE assistant_start_ops`); err != nil {
			t.Error(err)
		}
	}
	clear()
	t.Cleanup(clear)
	return NewFromDB(d), exec
}

func requireStorageCheckViolation(t *testing.T, err error, constraint string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != constraint {
		t.Fatalf("want check violation for %s, got %v", constraint, err)
	}
}

type startOpStoreProvider struct{ s *Store }

func (p startOpStoreProvider) StartOpStoreHandle() *Store { return p.s }

type embeddedDBWrapper struct {
	*db.DB
}

type nestedEmbeddedDBWrapper struct {
	*embeddedDBWrapper
}

type dbOverrideLikeWrapper struct {
	*db.DB
	over any
}

type cyclicEmbeddedWrapper struct {
	*cyclicEmbeddedWrapper
}

type customStartOpReader struct {
	called bool
}

func (c *customStartOpReader) AssistantStartOp(_ context.Context, opID proto.StartOpID) (*AssistantStartOp, error) {
	c.called = true
	return &AssistantStartOp{OpID: opID, State: AssistantStartOpDone}, nil
}

type fakeExecutor struct{}

func (*fakeExecutor) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}
func (*fakeExecutor) Query(context.Context, string, ...any) (pgx.Rows, error)   { return nil, nil }
func (*fakeExecutor) QueryRow(context.Context, string, ...any) pgx.Row          { return nil }
func (*fakeExecutor) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults    { return nil }
func (*fakeExecutor) Transaction(context.Context, func(pgx.Tx) error) error     { return nil }
func (*fakeExecutor) ReadSnapshot(context.Context, func(pgx.Tx) error) error    { return nil }
func (*fakeExecutor) TransactionContext(context.Context, func(context.Context, pgx.Tx) error) error {
	return nil
}

func TestStoreOf(t *testing.T) {
	if got := StoreOf(nil); got != nil {
		t.Fatalf("StoreOf(nil) = %v, want nil", got)
	}
	var nilStore *Store
	if got := StoreOf(nilStore); got != nil {
		t.Fatalf("StoreOf((*Store)(nil)) = %v, want nil", got)
	}
	var nilDB *db.DB
	if got := StoreOf(nilDB); got != nil {
		t.Fatalf("StoreOf((*db.DB)(nil)) = %v, want nil", got)
	}
	var nilHandle *db.SQLHandle
	if got := StoreOf(nilHandle); got != nil {
		t.Fatalf("StoreOf((*db.SQLHandle)(nil)) = %v, want nil", got)
	}
	var nilExec *fakeExecutor
	if got := StoreOf(nilExec); got != nil {
		t.Fatalf("StoreOf((*fakeExecutor)(nil)) = %v, want nil", got)
	}
	var nilWrapper *embeddedDBWrapper
	if got := StoreOf(nilWrapper); got != nil {
		t.Fatalf("StoreOf((*embeddedDBWrapper)(nil)) = %v, want nil", got)
	}
	if got := StoreOf(&embeddedDBWrapper{}); got != nil {
		t.Fatalf("StoreOf(&embeddedDBWrapper{DB: nil}) = %v, want nil", got)
	}
	if got := StoreOf(&nestedEmbeddedDBWrapper{}); got != nil {
		t.Fatalf("StoreOf(&nestedEmbeddedDBWrapper{nil}) = %v, want nil", got)
	}
	if got := StoreOf(&nestedEmbeddedDBWrapper{embeddedDBWrapper: &embeddedDBWrapper{}}); got != nil {
		t.Fatalf("StoreOf(nested nil *db.DB) = %v, want nil", got)
	}
	if got := StoreOf(dbOverrideLikeWrapper{over: struct{}{}}); got != nil {
		t.Fatalf("StoreOf(dbOverrideLikeWrapper{DB: nil}) = %v, want nil", got)
	}
	cyclic := &cyclicEmbeddedWrapper{}
	cyclic.cyclicEmbeddedWrapper = cyclic
	if got := StoreOf(cyclic); got != nil {
		t.Fatalf("StoreOf(cyclicEmbeddedWrapper) = %v, want nil", got)
	}
	if got := StoreOf("unrelated"); got != nil {
		t.Fatalf("StoreOf(string) = %v, want nil", got)
	}

	s := New(db.NewExecutor(&db.DB{}))
	if got := StoreOf(s); got != s {
		t.Fatalf("StoreOf(*Store) = %p, want %p", got, s)
	}
	if got := s.StartOpStoreHandle(); got != s {
		t.Fatalf("StartOpStoreHandle() = %p, want %p", got, s)
	}
	if got := StoreOf(startOpStoreProvider{s: s}); got != s {
		t.Fatalf("StoreOf(provider) = %p, want %p", got, s)
	}
	if got := StoreOf(&db.DB{}); got == nil {
		t.Fatal("StoreOf(&db.DB{}) = nil, want non-nil adapted *Store")
	}
	if got := StoreOf(&embeddedDBWrapper{DB: &db.DB{}}); got == nil {
		t.Fatal("StoreOf(&embeddedDBWrapper{DB: &db.DB{}}) = nil, want non-nil adapted *Store")
	}
	if got := StoreOf(embeddedDBWrapper{DB: &db.DB{}}); got == nil {
		t.Fatal("StoreOf(embeddedDBWrapper{DB: &db.DB{}}) = nil, want non-nil adapted *Store")
	}
	if got := StoreOf(&nestedEmbeddedDBWrapper{embeddedDBWrapper: &embeddedDBWrapper{DB: &db.DB{}}}); got == nil {
		t.Fatal("StoreOf(nested embedded *db.DB) = nil, want non-nil adapted *Store")
	}
	if got := StoreOf(dbOverrideLikeWrapper{DB: &db.DB{}, over: struct{}{}}); got == nil {
		t.Fatal("StoreOf(dbOverrideLikeWrapper{DB: &db.DB{}}) = nil, want non-nil adapted *Store")
	}
	h := db.NewExecutor(&db.DB{})
	if got := StoreOf(h); got == nil {
		t.Fatal("StoreOf(db.SQLHandle) = nil, want non-nil adapted *Store")
	}
	if got := StoreOf(&h); got == nil {
		t.Fatal("StoreOf(*db.SQLHandle) = nil, want non-nil adapted *Store")
	}
	if got := StoreOf(&fakeExecutor{}); got == nil {
		t.Fatal("StoreOf(&fakeExecutor{}) = nil, want non-nil adapted *Store")
	}
}

func TestResolve(t *testing.T) {
	type reader interface {
		AssistantStartOp(context.Context, proto.StartOpID) (*AssistantStartOp, error)
	}
	if _, ok := Resolve[reader](nil); ok {
		t.Fatal("Resolve(nil) succeeded, want false")
	}
	if _, ok := Resolve[reader]((*db.DB)(nil)); ok {
		t.Fatal("Resolve((*db.DB)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[reader]((*db.SQLHandle)(nil)); ok {
		t.Fatal("Resolve((*db.SQLHandle)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[reader]((*Store)(nil)); ok {
		t.Fatal("Resolve((*Store)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[reader]((*customStartOpReader)(nil)); ok {
		t.Fatal("Resolve((*customStartOpReader)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[reader]((*embeddedDBWrapper)(nil)); ok {
		t.Fatal("Resolve((*embeddedDBWrapper)(nil)) succeeded, want false")
	}
	if _, ok := Resolve[reader](&embeddedDBWrapper{}); ok {
		t.Fatal("Resolve(&embeddedDBWrapper{DB: nil}) succeeded, want false")
	}
	cyclic := &cyclicEmbeddedWrapper{}
	cyclic.cyclicEmbeddedWrapper = cyclic
	if _, ok := Resolve[reader](cyclic); ok {
		t.Fatal("Resolve(cyclicEmbeddedWrapper) succeeded, want false")
	}
	if _, ok := Resolve[reader]("unrelated"); ok {
		t.Fatal("Resolve(string) succeeded, want false")
	}

	// Custom fake is returned directly without wrapping.
	custom := &customStartOpReader{}
	gotCustom, ok := Resolve[reader](custom)
	if !ok || gotCustom != custom {
		t.Fatalf("Resolve(custom) = (%v, %v), want (%p, true)", gotCustom, ok, custom)
	}
	if row, err := gotCustom.AssistantStartOp(context.Background(), "op-custom"); err != nil || !custom.called || row == nil || row.State != AssistantStartOpDone {
		t.Fatalf("custom reader = (%+v, %v, called=%v)", row, err, custom.called)
	}

	// Raw *db.DB adapts through StoreOf and fails closed with ErrNilExecutor on detached DB.
	gotDB, ok := Resolve[reader](&db.DB{})
	if !ok || gotDB == nil {
		t.Fatalf("Resolve(&db.DB{}) = (%v, %v), want adapted *Store", gotDB, ok)
	}
	if _, err := gotDB.AssistantStartOp(context.Background(), "op-1"); !errors.Is(err, db.ErrNilExecutor) {
		t.Fatalf("adapted detached *db.DB err = %v, want db.ErrNilExecutor", err)
	}

	// Embedded *db.DB wrappers (direct, value, override-like, nested) adapt through StoreOf.
	for name, raw := range map[string]any{
		"ptr":      &embeddedDBWrapper{DB: &db.DB{}},
		"value":    embeddedDBWrapper{DB: &db.DB{}},
		"override": dbOverrideLikeWrapper{DB: &db.DB{}, over: struct{}{}},
		"nested":   &nestedEmbeddedDBWrapper{embeddedDBWrapper: &embeddedDBWrapper{DB: &db.DB{}}},
	} {
		gotWrapped, ok := Resolve[reader](raw)
		if !ok || gotWrapped == nil {
			t.Fatalf("Resolve(%s) = (%v, %v), want adapted *Store", name, gotWrapped, ok)
		}
		if _, err := gotWrapped.AssistantStartOp(context.Background(), "op-1"); !errors.Is(err, db.ErrNilExecutor) {
			t.Fatalf("adapted %s err = %v, want db.ErrNilExecutor", name, err)
		}
	}
}

func TestStoreZeroAndNilFailClosed(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	var nilHandle *db.SQLHandle
	var nilExec *fakeExecutor

	cases := []struct {
		name  string
		store *Store
	}{
		{"nil store", nil},
		{"zero store", &Store{}},
		{"nil executor", New(nil)},
		{"typed-nil executor", New(nilExec)},
		{"typed-nil SQLHandle", New(nilHandle)},
		{"zero SQLHandle", New(db.SQLHandle{})},
		{"nil db", NewFromDB(nil)},
		{"detached db", NewFromDB(&db.DB{})},
		{"direct typed-nil executor", &Store{exec: nilExec}},
		{"direct typed-nil SQLHandle", &Store{exec: nilHandle}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.store
			check := func(op string, err error) {
				t.Helper()
				if !errors.Is(err, db.ErrNilExecutor) {
					t.Errorf("%s err = %v, want db.ErrNilExecutor", op, err)
				}
			}
			_, _, err := s.BeginAssistantStartOp(ctx, AssistantStartOp{OpID: "op-nil", Caller: "phone", Digest: "d"})
			check("BeginAssistantStartOp", err)
			_, err = s.AssistantStartOp(ctx, "op-nil")
			check("AssistantStartOp", err)
			_, err = s.BindAssistantStartTarget(ctx, "op-nil", "m1")
			check("BindAssistantStartTarget", err)
			_, err = s.FinishAssistantStartOp(ctx, "op-nil", AssistantStartOpDone, []byte(`{"status":200}`))
			check("FinishAssistantStartOp", err)
			check("ForgetAssistantStartOp", s.ForgetAssistantStartOp(ctx, "op-nil"))
			_, err = s.ReconcileAssistantStartOp(ctx, "op-nil", "m1", []byte(`{"status":200}`))
			check("ReconcileAssistantStartOp", err)
			_, err = s.DeleteExpiredAssistantStartOp(ctx, "op-nil", now)
			check("DeleteExpiredAssistantStartOp", err)
			check("RecoverAssistantStartOps", s.RecoverAssistantStartOps(ctx))
			check("CleanupAssistantStartOps", s.CleanupAssistantStartOps(ctx, now))
		})
	}
}

// The state column's text and AssistantStartOpState convert both ways for every state the CHECK constraint allows,
// and any other text is no state.
func TestAssistantStartOpStateColumnText(t *testing.T) {
	for raw, want := range map[string]AssistantStartOpState{
		"pending": AssistantStartOpPending, "done": AssistantStartOpDone, "failed": AssistantStartOpFailed, "unknown": AssistantStartOpUnknown,
	} {
		got, ok := ParseAssistantStartOpState(raw)
		if !ok || got != want || !got.Valid() || got.String() != raw {
			t.Errorf("%q: parsed %v (%v), valid %v, written back %q", raw, got, ok, got.Valid(), got.String())
		}
	}
	for _, raw := range []string{"", "PENDING", " done", "started", "unknown\n"} {
		if got, ok := ParseAssistantStartOpState(raw); ok || got.Valid() || got != (AssistantStartOpState{}) {
			t.Errorf("%q read as state %q", raw, got.String())
		}
	}
	if (AssistantStartOpState{}).Valid() || (AssistantStartOpState{}).String() != "" {
		t.Error("the zero state is valid")
	}
}

func TestAssistantStartOpsLifecycleAndLateFinishAfterRecovery(t *testing.T) {
	if !slices.Contains(db.ManagerTables(), "assistant_start_ops") || slices.Contains(db.HubTables(), "assistant_start_ops") {
		t.Fatalf("assistant_start_ops must belong to ManagerTables only: manager=%v hub=%v",
			slices.Contains(db.ManagerTables(), "assistant_start_ops"), slices.Contains(db.HubTables(), "assistant_start_ops"))
	}
	ctx := t.Context()
	s, exec := openStore(t)

	begin := func(id proto.StartOpID, caller string) {
		t.Helper()
		op, claimed, err := s.BeginAssistantStartOp(ctx, AssistantStartOp{
			OpID: id, Caller: caller, Digest: "digest-" + id.String(),
		})
		if err != nil || !claimed || op == nil || op.State != AssistantStartOpPending || op.Caller != caller {
			t.Fatalf("claim (%s,%s): op=%+v claimed=%v err=%v", id, caller, op, claimed, err)
		}
	}
	read := func(id proto.StartOpID) *AssistantStartOp {
		t.Helper()
		op, err := s.AssistantStartOp(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return op
	}

	const sharedID proto.StartOpID = "00000000-0000-4000-8000-000000023538"
	begin(sharedID, "ext:lark")
	if stored, claimed, err := s.BeginAssistantStartOp(ctx, AssistantStartOp{
		OpID: sharedID, Caller: "ext:other", Digest: "other",
	}); err != nil || claimed || stored == nil || stored.Caller != "ext:lark" || stored.Digest != "digest-"+sharedID.String() {
		t.Fatalf("duplicate claim = (%+v, %v, %v)", stored, claimed, err)
	}

	const (
		late      proto.StartOpID = "00000000-0000-4000-8000-000000023539"
		forgotten proto.StartOpID = "00000000-0000-4000-8000-000000023540"
		final     proto.StartOpID = "00000000-0000-4000-8000-000000023541"
	)
	for _, id := range []proto.StartOpID{late, forgotten, final} {
		begin(id, "dev:phone")
	}
	if ok, err := s.BindAssistantStartTarget(ctx, final, "m1"); err != nil || !ok {
		t.Fatalf("bind target = %v, %v", ok, err)
	}
	if won, err := s.FinishAssistantStartOp(ctx, final, AssistantStartOpUnknown, []byte(`{"status":502,"body":{"code":"send_in_doubt"}}`)); err != nil || !won {
		t.Fatalf("receipt update won=%v, want true, err=%v", won, err)
	}
	if err := s.RecoverAssistantStartOps(ctx); err != nil {
		t.Fatal(err)
	}
	if op := read(late); op == nil || op.State != AssistantStartOpUnknown || op.RecoveredAt.IsZero() {
		t.Fatalf("recovered late op = %+v", op)
	}

	result := []byte(`{"status":200,"body":{"session":{"machine_id":"m1","session_id":"s1"}}}`)
	if won, err := s.FinishAssistantStartOp(ctx, late, AssistantStartOpDone, result); err != nil || !won {
		t.Fatalf("receipt update won=%v, want true, err=%v", won, err)
	}
	if op := read(late); op == nil || op.State != AssistantStartOpDone || len(op.Result) == 0 || !op.RecoveredAt.IsZero() {
		t.Fatalf("late finished op = %+v", op)
	}
	// Once finalized, a second write must not overwrite it.
	if won, err := s.FinishAssistantStartOp(ctx, late, AssistantStartOpFailed, []byte(`{"status":409}`)); err != nil || won {
		t.Fatalf("receipt update won=%v, want false, err=%v", won, err)
	}
	if op := read(late); op == nil || op.State != AssistantStartOpDone {
		t.Fatalf("finished op overwritten: %+v", op)
	}

	// ForgetAssistantStartOp drops a recovered receipt so a retry can claim it.
	if err := s.ForgetAssistantStartOp(ctx, forgotten); err != nil {
		t.Fatal(err)
	}
	if op := read(forgotten); op != nil {
		t.Fatalf("forgotten op survived: %+v", op)
	}

	// An executor-written unknown with a result is never overwritten by Finish or Forget,
	// but can be upgraded to done by ReconcileAssistantStartOp when the node confirms the session started.
	if won, err := s.FinishAssistantStartOp(ctx, final, AssistantStartOpDone, result); err != nil || won {
		t.Fatalf("receipt update won=%v, want false, err=%v", won, err)
	}
	if err := s.ForgetAssistantStartOp(ctx, final); err != nil {
		t.Fatal(err)
	}
	if op := read(final); op == nil || op.State != AssistantStartOpUnknown {
		t.Fatalf("executor unknown changed: %+v", op)
	}
	if won, err := s.ReconcileAssistantStartOp(ctx, final, "m2", result); err != nil || won {
		t.Fatalf("receipt update won=%v, want false, err=%v", won, err)
	}
	if op := read(final); op.State != AssistantStartOpUnknown || op.TargetMachineID != "m1" {
		t.Fatalf("wrong computer settled receipt: %+v", op)
	}
	if won, err := s.ReconcileAssistantStartOp(ctx, final, "m1", result); err != nil || !won {
		t.Fatalf("receipt update won=%v, want true, err=%v", won, err)
	}
	if op := read(final); op == nil || op.State != AssistantStartOpDone || string(op.Result) == "" {
		t.Fatalf("reconciled unknown = %+v", op)
	}

	// Expiry deletion and cleanup remove expired terminal rows while preserving live pending rows.
	const livePending proto.StartOpID = "00000000-0000-4000-8000-000000023542"
	begin(livePending, "ext:lark")
	if _, err := exec.Exec(ctx, `UPDATE assistant_start_ops SET created_at = now() - interval '31 days' WHERE op_id IN ($1, $2)`,
		late.String(), livePending.String()); err != nil {
		t.Fatal(err)
	}
	if deleted, err := s.DeleteExpiredAssistantStartOp(ctx, livePending, time.Now().Add(-30*24*time.Hour)); err != nil || deleted {
		t.Fatalf("DeleteExpiredAssistantStartOp touched pending row: deleted=%v err=%v", deleted, err)
	}
	if deleted, err := s.DeleteExpiredAssistantStartOp(ctx, late, time.Now().Add(-30*24*time.Hour)); err != nil || !deleted {
		t.Fatalf("DeleteExpiredAssistantStartOp expired row: deleted=%v err=%v", deleted, err)
	}
	if op := read(late); op != nil {
		t.Fatalf("expired op still present: %+v", op)
	}
	if _, err := exec.Exec(ctx, `UPDATE assistant_start_ops SET created_at = now() - interval '31 days' WHERE op_id = $1`, final.String()); err != nil {
		t.Fatal(err)
	}
	if err := s.CleanupAssistantStartOps(ctx, time.Now().Add(-30*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if op := read(final); op != nil {
		t.Fatalf("CleanupAssistantStartOps kept expired row: %+v", op)
	}
	if op := read(livePending); op == nil || op.State != AssistantStartOpPending {
		t.Fatalf("CleanupAssistantStartOps dropped pending row: %+v", op)
	}
}

func TestAssistantStartOpsStorageChecks(t *testing.T) {
	ctx := t.Context()
	_, exec := openStore(t)

	_, err := exec.Exec(ctx, `INSERT INTO assistant_start_ops (op_id, caller, digest, state)
		VALUES ('bad-state', '', 'd', 'bogus')`)
	requireStorageCheckViolation(t, err, "assistant_start_ops_state_check")

	for _, invalid := range []string{`[]`, `null`, `false`, `"text"`} {
		_, err = exec.Exec(ctx, `INSERT INTO assistant_start_ops (op_id, caller, digest, state, result)
			VALUES ('bad-result', '', 'd', 'done', $1)`, json.RawMessage(invalid))
		requireStorageCheckViolation(t, err, "assistant_start_ops_result_check")
	}
	if _, err := exec.Exec(ctx, `INSERT INTO assistant_start_ops (op_id, caller, digest, state, result)
		VALUES ('good-result', '', 'd', 'done', $1)`, json.RawMessage(`{"status":200,"body":{"session":{"session_id":"s1"}}}`)); err != nil {
		t.Fatalf("valid object result rejected: %v", err)
	}
}

func TestPendingAssistantStartOpsIndexed(t *testing.T) {
	ctx := context.Background()
	_, exec := openStore(t)

	var plan string
	if err := exec.TransactionContext(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `EXPLAIN `+recoverAssistantStartOpsSQL)
		if err != nil {
			return err
		}
		defer rows.Close()
		var lines []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				return err
			}
			lines = append(lines, line)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		plan = strings.Join(lines, "\n")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan, "assistant_start_ops_pending_idx") {
		t.Fatalf("RecoverAssistantStartOps does not use assistant_start_ops_pending_idx:\n%s", plan)
	}
}

// Only one successful bind authorizes a send, even when two workers picked the same target.
func TestAssistantStartTargetSingleAssignment(t *testing.T) {
	ctx := t.Context()
	s, _ := openStore(t)
	claim := func(id proto.StartOpID) {
		t.Helper()
		row, claimed, err := s.BeginAssistantStartOp(ctx, AssistantStartOp{OpID: id, Caller: "phone", Digest: "digest"})
		if err != nil || !claimed || row == nil || row.TargetMachineID != "" {
			t.Fatalf("claim = %+v, %v, %v", row, claimed, err)
		}
	}
	bind := func(id proto.StartOpID, target wireids.MachineID, want bool) {
		t.Helper()
		if ok, err := s.BindAssistantStartTarget(ctx, id, target); err != nil || ok != want {
			t.Fatalf("bind %s to %q = %v, %v, want %v", id, target, ok, err, want)
		}
	}
	bind("missing", "first", false)
	claim("bound")
	bind("bound", "", false)
	bind("bound", "first", true)
	bind("bound", "first", false)
	bind("bound", "second", false)
	claim("legacy")
	claim("finished")
	if won, err := s.FinishAssistantStartOp(ctx, "finished", AssistantStartOpFailed, nil); err != nil || !won {
		t.Fatalf("receipt update won=%v, want true, err=%v", won, err)
	}
	bind("finished", "first", false)
	if err := s.RecoverAssistantStartOps(ctx); err != nil {
		t.Fatal(err)
	}
	bind("legacy", "second", false)
	if won, err := s.ReconcileAssistantStartOp(ctx, "legacy", "second", []byte(`{"status":200}`)); err != nil || won {
		t.Fatalf("receipt update won=%v, want false, err=%v", won, err)
	}
	for id, want := range map[proto.StartOpID]wireids.MachineID{"bound": "first", "legacy": ""} {
		row, err := s.AssistantStartOp(ctx, id)
		if err != nil || row == nil || row.State != AssistantStartOpUnknown || row.TargetMachineID != want {
			t.Fatalf("recovered %s = %+v, %v", id, row, err)
		}
	}
}
