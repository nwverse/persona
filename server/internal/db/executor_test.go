package db

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestHasHubSet(t *testing.T) {
	if HasHubSet(nil) {
		t.Error("HasHubSet(nil) = true, want false")
	}
	var nilHandle *SQLHandle
	if HasHubSet(nilHandle) {
		t.Error("HasHubSet((*SQLHandle)(nil)) = true, want false")
	}
	if HasHubSet(SQLHandle{}) {
		t.Error("HasHubSet(SQLHandle{}) = true, want false")
	}
	if HasHubSet(NewExecutor(nil)) {
		t.Error("HasHubSet(NewExecutor(nil)) = true, want false")
	}
	if HasHubSet(NewExecutor(&DB{sets: ManagerSet})) {
		t.Error("HasHubSet(ManagerSet) = true, want false")
	}
	if !HasHubSet(NewExecutor(&DB{sets: HubSet})) {
		t.Error("HasHubSet(HubSet) = false, want true")
	}
	if !HasHubSet(NewExecutor(&DB{sets: AllSets})) {
		t.Error("HasHubSet(AllSets) = false, want true")
	}
	hubHandle := NewExecutor(&DB{sets: HubSet})
	if !HasHubSet(&hubHandle) {
		t.Error("HasHubSet(&hubHandle) = false, want true")
	}
}

func TestSQLHandleZeroAndNilFailClosed(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		handle SQLHandle
	}{
		{"zero", SQLHandle{}},
		{"nil_db", NewExecutor(nil)},
		{"nil_pool", NewExecutor(&DB{})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tc.handle.Exec(ctx, "SELECT 1"); !errors.Is(err, ErrNilExecutor) {
				t.Errorf("Exec() err = %v, want ErrNilExecutor", err)
			}
			rows, err := tc.handle.Query(ctx, "SELECT 1")
			if !errors.Is(err, ErrNilExecutor) {
				t.Errorf("Query() err = %v, want ErrNilExecutor", err)
			}
			if rows == nil || !errors.Is(rows.Err(), ErrNilExecutor) {
				t.Errorf("Query() rows.Err() = %v, want ErrNilExecutor", rows)
			}
			var one int
			if err := tc.handle.QueryRow(ctx, "SELECT 1").Scan(&one); !errors.Is(err, ErrNilExecutor) {
				t.Errorf("QueryRow().Scan() err = %v, want ErrNilExecutor", err)
			}
			br := tc.handle.SendBatch(ctx, &pgx.Batch{})
			if err := br.Close(); !errors.Is(err, ErrNilExecutor) {
				t.Errorf("SendBatch().Close() err = %v, want ErrNilExecutor", err)
			}
			called := false
			if err := tc.handle.Transaction(ctx, func(pgx.Tx) error { called = true; return nil }); !errors.Is(err, ErrNilExecutor) {
				t.Errorf("Transaction() err = %v, want ErrNilExecutor", err)
			}
			if err := tc.handle.TransactionContext(ctx, func(context.Context, pgx.Tx) error { called = true; return nil }); !errors.Is(err, ErrNilExecutor) {
				t.Errorf("TransactionContext() err = %v, want ErrNilExecutor", err)
			}
			if err := tc.handle.ReadSnapshot(ctx, func(pgx.Tx) error { called = true; return nil }); !errors.Is(err, ErrNilExecutor) {
				t.Errorf("ReadSnapshot() err = %v, want ErrNilExecutor", err)
			}
			if called {
				t.Error("transaction callback was invoked on a nil/detached SQLHandle")
			}
		})
	}
}

func TestSQLHandleExecQueryTxAndSnapshot(t *testing.T) {
	d := open(t)
	var exec Executor = NewExecutor(d)
	ctx := context.Background()

	// Single-statement Querier helpers work identically on SQLHandle and pgx.Tx.
	readOne := func(q Querier) (int, error) {
		var n int
		err := q.QueryRow(ctx, "SELECT 1").Scan(&n)
		return n, err
	}
	if n, err := readOne(exec); err != nil || n != 1 {
		t.Fatalf("QueryRow via SQLHandle = (%d, %v), want (1, nil)", n, err)
	}

	if _, err := exec.Exec(ctx, "SELECT 1"); err != nil {
		t.Fatalf("Exec via SQLHandle: %v", err)
	}

	rows, err := exec.Query(ctx, "SELECT generate_series(1, 2)")
	if err != nil {
		t.Fatalf("Query via SQLHandle: %v", err)
	}
	var vals []int
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			rows.Close()
			t.Fatalf("Scan: %v", err)
		}
		vals = append(vals, v)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("rows.Err(): %v", err)
	}
	if len(vals) != 2 || vals[0] != 1 || vals[1] != 2 {
		t.Fatalf("Query vals = %v, want [1 2]", vals)
	}

	var batch pgx.Batch
	batch.Queue("SELECT 7")
	br := exec.SendBatch(ctx, &batch)
	var seven int
	if err := br.QueryRow().Scan(&seven); err != nil || seven != 7 {
		_ = br.Close()
		t.Fatalf("SendBatch QueryRow = (%d, %v), want (7, nil)", seven, err)
	}
	if err := br.Close(); err != nil {
		t.Fatalf("SendBatch Close: %v", err)
	}

	// Transaction commits and hands out a pgx.Tx satisfying Querier.
	if err := exec.Transaction(ctx, func(tx pgx.Tx) error {
		n, err := readOne(tx)
		if err != nil || n != 1 {
			return errors.New("unexpected tx readOne result")
		}
		return nil
	}); err != nil {
		t.Fatalf("Transaction via SQLHandle: %v", err)
	}

	// ReadSnapshot uses a read-only RepeatableRead transaction.
	if err := exec.ReadSnapshot(ctx, func(tx pgx.Tx) error {
		var ro, iso string
		if err := tx.QueryRow(ctx, "SHOW transaction_read_only").Scan(&ro); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, "SHOW transaction_isolation").Scan(&iso); err != nil {
			return err
		}
		if ro != "on" || iso != "repeatable read" {
			t.Errorf("ReadSnapshot got read_only=%q isolation=%q, want on / repeatable read", ro, iso)
		}
		return nil
	}); err != nil {
		t.Fatalf("ReadSnapshot via SQLHandle: %v", err)
	}
}

func TestSQLHandleTransactionContextEnforcesReentrantGuard(t *testing.T) {
	d, _ := guardedTestDB(t, AllSets, WithMaxConns(1), WithStrictReentrant())
	exec := NewExecutor(d)
	ctx := context.Background()

	err := exec.TransactionContext(ctx, func(tctx context.Context, tx pgx.Tx) error {
		var ok int
		if err := tx.QueryRow(tctx, "SELECT 1").Scan(&ok); err != nil {
			return err
		}
		// Asking the parent SQLHandle for a second connection on tctx must trip the #18578 re-entry guard.
		return exec.QueryRow(tctx, "SELECT 1").Scan(&ok)
	})
	if !errors.Is(err, ErrReentrantPoolAcquire) {
		t.Fatalf("re-entrant SQLHandle.QueryRow inside TransactionContext = %v, want ErrReentrantPoolAcquire", err)
	}
}

func TestRequireWriterLeaseTxFailClosedWithoutLease(t *testing.T) {
	if err := RequireWriterLeaseTx(context.Background(), nil); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("RequireWriterLeaseTx(nil) = %v, want ErrWriterLeaseLost", err)
	}
}

func TestRequireWriterLeaseTxEnforcesLiveEpoch(t *testing.T) {
	d := open(t)
	exec := NewExecutor(d)
	ctx := t.Context()

	// Unleased DB must fail closed inside Transaction.
	if err := exec.Transaction(ctx, func(tx pgx.Tx) error {
		return RequireWriterLeaseTx(ctx, tx)
	}); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("unleased RequireWriterLeaseTx = %v, want ErrWriterLeaseLost", err)
	}

	lease, err := d.AcquireManagerWriterLease(ctx, "exec-test", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	d.SetWriterLease(lease)
	if err := exec.Transaction(ctx, func(tx pgx.Tx) error {
		return RequireWriterLeaseTx(ctx, tx)
	}); err != nil {
		t.Fatalf("active lease RequireWriterLeaseTx = %v, want nil", err)
	}

	if _, err := connectTestDB(t).TakeoverManagerWriterLease(ctx, "exec-next", time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := exec.Transaction(ctx, func(tx pgx.Tx) error {
		return RequireWriterLeaseTx(ctx, tx)
	}); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("superseded lease RequireWriterLeaseTx = %v, want ErrWriterLeaseLost", err)
	}
}

type stubTxExecutor struct {
	Executor
	called int
	txErr  error
}

func (s *stubTxExecutor) TransactionContext(ctx context.Context, fn func(context.Context, pgx.Tx) error) error {
	s.called++
	if s.txErr != nil {
		return s.txErr
	}
	return fn(ctx, nil)
}

func TestFencedWriteTxFailClosedAndNonHandleExecutor(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		exec Executor
	}{
		{"nil_interface", nil},
		{"zero_handle", SQLHandle{}},
		{"nil_db", NewExecutor(nil)},
		{"detached_db", NewExecutor(&DB{})},
		{"nil_ptr_handle", (*SQLHandle)(nil)},
		{"detached_ptr_handle", &SQLHandle{db: &DB{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			err := FencedWriteTx(ctx, tc.exec, "kb_source_events", func(context.Context, pgx.Tx) error {
				called = true
				return nil
			})
			if !errors.Is(err, ErrNilExecutor) {
				t.Fatalf("FencedWriteTx() err = %v, want ErrNilExecutor", err)
			}
			if called {
				t.Fatal("callback invoked on nil/detached executor")
			}
		})
	}

	stub := &stubTxExecutor{}
	ran := false
	if err := FencedWriteTx(ctx, stub, "kb_source_events", func(context.Context, pgx.Tx) error {
		ran = true
		return nil
	}); err != nil {
		t.Fatalf("FencedWriteTx(stub) = %v, want nil", err)
	}
	if stub.called != 1 || !ran {
		t.Fatalf("stub.called=%d ran=%v, want 1 / true", stub.called, ran)
	}

	sentinel := errors.New("tx boom")
	stubErr := &stubTxExecutor{txErr: sentinel}
	if err := FencedWriteTx(ctx, stubErr, "kb_source_events", func(context.Context, pgx.Tx) error {
		return nil
	}); !errors.Is(err, sentinel) {
		t.Fatalf("FencedWriteTx(stubErr) = %v, want %v", err, sentinel)
	}
}

func TestFencedWriteTxPreservesUnleasedObserveAndEnforceSemantics(t *testing.T) {
	d1 := open(t)
	d2 := connectTestDB(t)
	ctx := t.Context()
	exec := NewExecutor(d1)

	// Unleased DB runs with zero fence checks.
	if err := FencedWriteTx(ctx, exec, "kb_source_events", func(txCtx context.Context, tx pgx.Tx) error {
		var one int
		return tx.QueryRow(txCtx, `SELECT 1`).Scan(&one)
	}); err != nil {
		t.Fatalf("unleased FencedWriteTx = %v", err)
	}
	if got := d1.WriterFenceStats().CheckedTotal; got != 0 {
		t.Fatalf("unleased CheckedTotal = %d, want 0", got)
	}

	// Active lease stamps persona.writer_epoch and counts one check.
	l1, err := d1.AcquireManagerWriterLease(ctx, "fenced-exec-1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	d1.SetWriterLease(l1)
	var epoch string
	if err := FencedWriteTx(ctx, exec, "kb_source_events", func(txCtx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(txCtx, `SELECT current_setting('persona.writer_epoch', true)`).Scan(&epoch)
	}); err != nil {
		t.Fatalf("active lease FencedWriteTx = %v", err)
	}
	if epoch != "1" {
		t.Fatalf("persona.writer_epoch = %q, want %q", epoch, "1")
	}

	// Supersede d1's lease with d2.
	if _, err := d2.TakeoverManagerWriterLease(ctx, "fenced-exec-2", time.Minute); err != nil {
		t.Fatal(err)
	}

	// Observe mode logs/counts stale write and allows fn to run.
	d1.SetWriterFenceMode(WriterFenceModeObserve)
	d1.SetWriterFenceLogf(func(string, ...any) {})
	ran := false
	if err := FencedWriteTx(ctx, exec, "kb_source_events", func(context.Context, pgx.Tx) error {
		ran = true
		return nil
	}); err != nil {
		t.Fatalf("observe mode stale FencedWriteTx = %v, want nil", err)
	}
	if !ran || d1.WriterFenceStats().ObservedStaleTotal != 1 {
		t.Fatalf("observe mode ran=%v observed=%d, want true / 1", ran, d1.WriterFenceStats().ObservedStaleTotal)
	}

	// Enforce mode fails closed with ErrWriterLeaseLost and increments EnforcedStaleTotal.
	d1.SetWriterFenceMode(WriterFenceModeEnforce)
	ran = false
	if err := FencedWriteTx(ctx, exec, "kb_source_events", func(context.Context, pgx.Tx) error {
		ran = true
		return nil
	}); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("enforce mode stale FencedWriteTx = %v, want ErrWriterLeaseLost", err)
	}
	if ran || d1.WriterFenceStats().EnforcedStaleTotal != 1 {
		t.Fatalf("enforce mode ran=%v enforced=%d, want false / 1", ran, d1.WriterFenceStats().EnforcedStaleTotal)
	}
}

type stubSavepointTx struct {
	pgx.Tx
	subBegins   int
	subCommits  int
	subRollback int
}

func (t *stubSavepointTx) Begin(context.Context) (pgx.Tx, error) {
	t.subBegins++
	return &stubSubTx{parent: t}, nil
}

type stubSubTx struct {
	pgx.Tx
	parent *stubSavepointTx
	closed bool
}

func (s *stubSubTx) Commit(context.Context) error {
	if s.closed {
		return pgx.ErrTxClosed
	}
	s.closed = true
	s.parent.subCommits++
	return nil
}

func (s *stubSubTx) Rollback(context.Context) error {
	if s.closed {
		return pgx.ErrTxClosed
	}
	s.closed = true
	s.parent.subRollback++
	return nil
}

type stubWriteBatchesExecutor struct {
	Executor
	txCalls int
	txErr   error
	tx      *stubSavepointTx
}

func (s *stubWriteBatchesExecutor) Transaction(_ context.Context, fn func(pgx.Tx) error) error {
	s.txCalls++
	if s.txErr != nil {
		return s.txErr
	}
	return fn(s.tx)
}

func TestWriteBatchesFailClosedAndNonHandleExecutor(t *testing.T) {
	ctx := context.Background()

	// n == 0 succeeds without touching the executor.
	if rejected, err := WriteBatches(ctx, nil, 0, func(pgx.Tx, int, int) error {
		t.Fatal("callback invoked when n == 0")
		return nil
	}); err != nil || rejected != nil {
		t.Fatalf("WriteBatches(n=0) = (%v, %v), want (nil, nil)", rejected, err)
	}

	for _, tc := range []struct {
		name string
		exec Executor
	}{
		{"nil_interface", nil},
		{"zero_handle", SQLHandle{}},
		{"nil_db", NewExecutor(nil)},
		{"detached_db", NewExecutor(&DB{})},
		{"nil_ptr_handle", (*SQLHandle)(nil)},
		{"detached_ptr_handle", &SQLHandle{db: &DB{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			rejected, err := WriteBatches(ctx, tc.exec, 2, func(pgx.Tx, int, int) error {
				called = true
				return nil
			})
			if !errors.Is(err, ErrNilExecutor) || rejected != nil {
				t.Fatalf("WriteBatches() = (%v, %v), want (nil, ErrNilExecutor)", rejected, err)
			}
			if called {
				t.Fatal("callback invoked on nil/detached executor")
			}
		})
	}

	// Non-handle Executor: happy path runs one transaction across [0, n).
	spTx := &stubSavepointTx{}
	stub := &stubWriteBatchesExecutor{tx: spTx}
	var ranges [][2]int
	rejected, err := WriteBatches(ctx, stub, 3, func(_ pgx.Tx, start, end int) error {
		ranges = append(ranges, [2]int{start, end})
		return nil
	})
	if err != nil || rejected != nil || stub.txCalls != 1 || len(ranges) != 1 || ranges[0] != [2]int{0, 3} {
		t.Fatalf("happy path: rejected=%v err=%v txCalls=%d ranges=%v", rejected, err, stub.txCalls, ranges)
	}

	// Non-handle Executor: a PG 22xxx rejection retries per item under savepoints.
	spTx = &stubSavepointTx{}
	stub = &stubWriteBatchesExecutor{tx: spTx}
	rowReject := &pgconn.PgError{Code: "22008", Message: "timestamp out of range"}
	rejected, err = WriteBatches(ctx, stub, 3, func(_ pgx.Tx, start, end int) error {
		if start == 0 && end == 3 {
			return rowReject
		}
		if start == 1 {
			return rowReject
		}
		return nil
	})
	if err != nil || len(rejected) != 3 || rejected[0] != nil || !errors.Is(rejected[1], rowReject) || rejected[2] != nil {
		t.Fatalf("savepoint retry: rejected=%v err=%v", rejected, err)
	}
	if stub.txCalls != 2 || spTx.subBegins != 3 || spTx.subCommits != 2 || spTx.subRollback != 1 {
		t.Fatalf("savepoint counts: txCalls=%d begins=%d commits=%d rollbacks=%d",
			stub.txCalls, spTx.subBegins, spTx.subCommits, spTx.subRollback)
	}
}

type stubTxOptionsExecutor struct {
	Executor
	calls int
	opts  pgx.TxOptions
	err   error
}

func (s *stubTxOptionsExecutor) BeginTxWithOptions(_ context.Context, opts pgx.TxOptions, fn func(pgx.Tx) error) error {
	s.calls++
	s.opts = opts
	if s.err != nil {
		return s.err
	}
	return fn(nil)
}

func TestBeginTxWithOptionsFailClosedAndCustomExecutors(t *testing.T) {
	ctx := context.Background()
	wantOpts := pgx.TxOptions{IsoLevel: pgx.Serializable}

	for _, tc := range []struct {
		name string
		exec Executor
	}{
		{"nil_interface", nil},
		{"zero_handle", SQLHandle{}},
		{"nil_db", NewExecutor(nil)},
		{"detached_db", NewExecutor(&DB{})},
		{"nil_ptr_handle", (*SQLHandle)(nil)},
		{"detached_ptr_handle", &SQLHandle{db: &DB{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			if err := BeginTxWithOptions(ctx, tc.exec, wantOpts, func(pgx.Tx) error {
				called = true
				return nil
			}); !errors.Is(err, ErrNilExecutor) {
				t.Fatalf("BeginTxWithOptions() = %v, want ErrNilExecutor", err)
			}
			if called {
				t.Fatal("callback invoked on nil/detached executor")
			}
		})
	}

	// Custom executor implementing optional BeginTxWithOptions receives opts directly.
	optStub := &stubTxOptionsExecutor{}
	called := false
	if err := BeginTxWithOptions(ctx, optStub, wantOpts, func(pgx.Tx) error {
		called = true
		return nil
	}); err != nil {
		t.Fatalf("BeginTxWithOptions(optStub) = %v", err)
	}
	if !called || optStub.calls != 1 || optStub.opts != wantOpts {
		t.Fatalf("optStub: called=%v calls=%d opts=%+v, want true 1 %+v", called, optStub.calls, optStub.opts, wantOpts)
	}

	// Plain custom executor falls back to Transaction.
	plainStub := &stubWriteBatchesExecutor{tx: &stubSavepointTx{}}
	called = false
	if err := BeginTxWithOptions(ctx, plainStub, wantOpts, func(pgx.Tx) error {
		called = true
		return nil
	}); err != nil {
		t.Fatalf("BeginTxWithOptions(plainStub) = %v", err)
	}
	if !called || plainStub.txCalls != 1 {
		t.Fatalf("plainStub: called=%v txCalls=%d, want true 1", called, plainStub.txCalls)
	}
}

func TestBeginTxWithOptionsSerializablePostgres(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	var iso string
	if err := BeginTxWithOptions(ctx, NewExecutor(d), pgx.TxOptions{IsoLevel: pgx.Serializable}, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SHOW transaction_isolation`).Scan(&iso)
	}); err != nil {
		t.Fatalf("BeginTxWithOptions(Serializable) = %v", err)
	}
	if iso != "serializable" {
		t.Fatalf("transaction_isolation = %q, want %q", iso, "serializable")
	}
}

func TestWriterLeaseInfoAndCheckWriterLeaseEpochTxFailClosed(t *testing.T) {
	ctx := context.Background()

	// Nil / zero / non-handle executors return zero values from WriterLeaseInfo.
	for _, tc := range []struct {
		name string
		exec Executor
	}{
		{"nil_interface", nil},
		{"zero_handle", SQLHandle{}},
		{"nil_db", NewExecutor(nil)},
		{"nil_ptr_handle", (*SQLHandle)(nil)},
		{"non_handle_stub", &stubWriteBatchesExecutor{}},
	} {
		t.Run("info_"+tc.name, func(t *testing.T) {
			epoch, from, expires, renewed := WriterLeaseInfo(tc.exec)
			if epoch != 0 || from != 0 || !expires.IsZero() || renewed != nil {
				t.Fatalf("WriterLeaseInfo() = (%d, %d, %v, %v), want (0, 0, zero, nil)", epoch, from, expires, renewed)
			}
		})
	}

	// Attached *DB (even without pool) exposes lease binding + renewal channel.
	d := &DB{}
	h := NewExecutor(d)
	epoch, from, expires, ch0 := WriterLeaseInfo(h)
	if epoch != 0 || from != 0 || !expires.IsZero() || ch0 == nil {
		t.Fatalf("unleased WriterLeaseInfo = (%d, %d, %v, %v), want (0, 0, zero, non-nil ch)", epoch, from, expires, ch0)
	}
	exp := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	d.SetWriterLease(&ManagerWriterLease{Epoch: 4, ExpiresAt: exp, Probation: true})
	epoch, from, expires, _ = WriterLeaseInfo(h)
	if epoch != 4 || from != 0 || !expires.IsZero() {
		t.Fatalf("probation WriterLeaseInfo = (%d, %d, %v), want (4, 0, zero)", epoch, from, expires)
	}
	d.SetWriterLease(&ManagerWriterLease{Epoch: 5, takeBackFrom: 3, ExpiresAt: exp})
	select {
	case <-ch0:
	default:
		t.Fatal("takeback SetWriterLease did not close WriterLeaseInfo renewal channel")
	}
	epoch, from, expires, _ = WriterLeaseInfo(&h)
	if epoch != 5 || from != 3 || !expires.Equal(exp) {
		t.Fatalf("active WriterLeaseInfo = (%d, %d, %v), want (5, 3, %v)", epoch, from, expires, exp)
	}

	// CheckWriterLeaseEpochTx fails closed on nil/detached executors and non-writerTx with pinned epoch.
	for _, tc := range []struct {
		name string
		exec Executor
	}{
		{"nil_interface", nil},
		{"zero_handle", SQLHandle{}},
		{"nil_db", NewExecutor(nil)},
		{"detached_db", NewExecutor(&DB{})},
		{"nil_ptr_handle", (*SQLHandle)(nil)},
		{"detached_ptr_handle", &SQLHandle{db: &DB{}}},
	} {
		t.Run("check_"+tc.name, func(t *testing.T) {
			if err := CheckWriterLeaseEpochTx(ctx, tc.exec, nil, 0); !errors.Is(err, ErrNilExecutor) {
				t.Fatalf("CheckWriterLeaseEpochTx(0) err = %v, want ErrNilExecutor", err)
			}
			if err := CheckWriterLeaseEpochTx(ctx, tc.exec, nil, 1); !errors.Is(err, ErrNilExecutor) {
				t.Fatalf("CheckWriterLeaseEpochTx(1) err = %v, want ErrNilExecutor", err)
			}
		})
	}
	stub := &stubWriteBatchesExecutor{}
	if err := CheckWriterLeaseEpochTx(ctx, stub, nil, 0); err != nil {
		t.Fatalf("non-handle CheckWriterLeaseEpochTx(0) err = %v, want nil", err)
	}
	if err := CheckWriterLeaseEpochTx(ctx, stub, nil, 2); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("non-handle CheckWriterLeaseEpochTx(2) err = %v, want ErrWriterLeaseLost", err)
	}

	// CheckProjectionWriterTx is a no-op on nil or non-writerTx handles (matching checkProjectionWriter).
	if err := CheckProjectionWriterTx(ctx, nil); err != nil {
		t.Fatalf("CheckProjectionWriterTx(nil) err = %v, want nil", err)
	}

	// VerifyWriterLease fails closed on nil/detached executors and delegates to Transaction on custom executors.
	for _, tc := range []struct {
		name string
		exec Executor
	}{
		{"nil_interface", nil},
		{"zero_handle", SQLHandle{}},
		{"nil_db", NewExecutor(nil)},
		{"detached_db", NewExecutor(&DB{})},
		{"nil_ptr_handle", (*SQLHandle)(nil)},
		{"detached_ptr_handle", &SQLHandle{db: &DB{}}},
	} {
		t.Run("verify_"+tc.name, func(t *testing.T) {
			if err := VerifyWriterLease(ctx, tc.exec); !errors.Is(err, ErrNilExecutor) {
				t.Fatalf("VerifyWriterLease() err = %v, want ErrNilExecutor", err)
			}
		})
	}
	if err := VerifyWriterLease(ctx, stub); err != nil {
		t.Fatalf("non-handle VerifyWriterLease err = %v, want nil", err)
	}
}
