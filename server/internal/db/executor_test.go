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
