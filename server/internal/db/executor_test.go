package db

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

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
