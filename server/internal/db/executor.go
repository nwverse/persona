package db

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrNilExecutor reports a SQL or transaction call against a nil or detached SQLHandle/DB handle.
var ErrNilExecutor = errors.New("db: database handle is nil")

// Querier is the narrow single-statement SQL surface shared by a SQLHandle, a guarded pool, and pgx.Tx.
// Domain-owned stores under server/internal/<domain> can write SQL helpers once against Querier and
// call them both directly on a SQLHandle and inside a Transaction or ReadSnapshot callback.
type Querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// TxRunner opens short, bounded transactions and repeatable-read snapshots on the underlying pool
// while preserving #18578 pool guards, role bulkheads, and manager writer-lease fencing.
//
// Callers follow the #18578 boundary rules: never perform network/RPC/model I/O or same-pool queries
// while a transaction or open pgx.Rows is held; inside TransactionContext, run statements through
// the passed pgx.Tx (queries through the parent SQLHandle on that ctx are flagged as re-entrant).
type TxRunner interface {
	Transaction(ctx context.Context, fn func(pgx.Tx) error) error
	TransactionContext(ctx context.Context, fn func(context.Context, pgx.Tx) error) error
	ReadSnapshot(ctx context.Context, fn func(pgx.Tx) error) error
}

// Executor is the minimal domain-neutral PostgreSQL execution and transaction seam for stores that
// live in their own bounded-context packages instead of adding methods to *DB.
type Executor interface {
	Querier
	TxRunner
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
}

// SQLHandle is the concrete Executor backed by a *DB's guardedPool. It is a thin value wrapper created
// with NewExecutor(d) so domain stores can execute SQL and transactions without adding methods to *DB.
type SQLHandle struct {
	db *DB
}

var (
	_ Querier  = SQLHandle{}
	_ TxRunner = SQLHandle{}
	_ Executor = SQLHandle{}
	_ Querier  = (pgx.Tx)(nil)
)

// NewExecutor wraps d as a lightweight SQL/transaction Executor over d's guarded pool, role bulkheads,
// and writer-lease fence. A nil d yields an error-returning SQLHandle (ErrNilExecutor) rather than panicking.
func NewExecutor(d *DB) SQLHandle {
	return SQLHandle{db: d}
}

// Attached reports whether h is backed by an attached *DB pool. A zero SQLHandle
// or one created from a nil or detached *DB reports false.
func (h SQLHandle) Attached() bool {
	return h.db != nil && h.db.pool != nil
}

// HasHubSet reports whether exec is backed by a *DB whose migration sets include HubSet.
// Returns false for nil, detached, manager-only, or non-SQLHandle executors.
func HasHubSet(exec Executor) bool {
	d := sqlHandleDB(exec)
	return d != nil && d.sets&HubSet != 0
}

// Exec runs one statement on the guarded pool selected by ctx's PoolRole.
func (h SQLHandle) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if h.db == nil || h.db.pool == nil {
		return pgconn.CommandTag{}, ErrNilExecutor
	}
	return h.db.pool.Exec(ctx, sql, args...)
}

// Query runs one read statement on the guarded pool selected by ctx's PoolRole.
// Callers must close the returned rows before invoking callbacks or performing I/O (#18578 R1).
func (h SQLHandle) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if h.db == nil || h.db.pool == nil {
		return errRows{err: ErrNilExecutor}, ErrNilExecutor
	}
	return h.db.pool.Query(ctx, sql, args...)
}

// QueryRow runs one single-row read on the guarded pool selected by ctx's PoolRole.
func (h SQLHandle) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if h.db == nil || h.db.pool == nil {
		return errRow{err: ErrNilExecutor}
	}
	return h.db.pool.QueryRow(ctx, sql, args...)
}

// SendBatch sends a pgx.Batch on one connection borrowed from the guarded pool selected by ctx's PoolRole.
// Callers must close the returned BatchResults to release the connection.
func (h SQLHandle) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	if h.db == nil || h.db.pool == nil {
		return errBatchResults{err: ErrNilExecutor}
	}
	return h.db.pool.SendBatch(ctx, b)
}

// Transaction runs fn in one transaction on the guarded pool, wrapping tx with the manager writer lease
// when present.
func (h SQLHandle) Transaction(ctx context.Context, fn func(pgx.Tx) error) error {
	if h.db == nil || h.db.pool == nil {
		return ErrNilExecutor
	}
	return h.db.Transaction(ctx, fn)
}

// TransactionContext runs fn in one transaction whose ctx carries the #18578 re-entry txScope: queries
// through the pool on that ctx are detected (and refused in strict mode) while queries on tx succeed.
func (h SQLHandle) TransactionContext(ctx context.Context, fn func(context.Context, pgx.Tx) error) error {
	if h.db == nil || h.db.pool == nil {
		return ErrNilExecutor
	}
	return h.db.TransactionContext(ctx, fn)
}

// ReadSnapshot runs related reads against one RepeatableRead read-only transaction snapshot.
func (h SQLHandle) ReadSnapshot(ctx context.Context, fn func(pgx.Tx) error) error {
	if h.db == nil || h.db.pool == nil {
		return ErrNilExecutor
	}
	return ReadSnapshot(ctx, h.db, fn)
}

// RequireWriterLeaseTx verifies inside tx that the database holds an active, live manager writer
// lease, locking the lease row FOR KEY SHARE and stamping persona.writer_epoch for the rest of tx.
// Unlike checkProjectionWriter, it fails closed with ErrWriterLeaseLost when no writer lease is bound
// to the database or when tx was not opened with a lease.
func RequireWriterLeaseTx(ctx context.Context, tx pgx.Tx) error {
	w, ok := tx.(*writerTx)
	if !ok || w.db == nil || w.lease == nil {
		return ErrWriterLeaseLost
	}
	return w.db.checkWriterLeaseTx(ctx, w, w.lease)
}

// FencedWriteTx runs fn in a transaction over exec and, when exec is a SQLHandle backed by a leased
// manager *DB, fences the write with fenceWriterTx under the DB's observe/enforce WriterFenceMode
// (with zero extra lock/query overhead on HubSet or when unleased). Any other non-nil Executor runs
// fn via TransactionContext; a nil or detached executor fails closed with ErrNilExecutor.
func FencedWriteTx(ctx context.Context, exec Executor, tableName string, fn func(context.Context, pgx.Tx) error) error {
	if exec == nil {
		return ErrNilExecutor
	}
	switch h := exec.(type) {
	case SQLHandle:
		if h.db == nil || h.db.pool == nil {
			return ErrNilExecutor
		}
		return h.db.fencedWriteTx(ctx, tableName, fn)
	case *SQLHandle:
		if h == nil || h.db == nil || h.db.pool == nil {
			return ErrNilExecutor
		}
		return h.db.fencedWriteTx(ctx, tableName, fn)
	default:
		return exec.TransactionContext(ctx, fn)
	}
}

// BeginTxWithOptions runs fn in a transaction with explicit pgx.TxOptions (such as pgx.Serializable)
// over exec's underlying guarded pool, preserving #18578 pool-guard and role-bulkhead semantics.
// A nil or detached executor fails closed with ErrNilExecutor. Non-SQLHandle executors that implement
// BeginTxWithOptions(context.Context, pgx.TxOptions, func(pgx.Tx) error) error receive opts directly;
// all other non-nil Executors fall back to exec.Transaction.
func BeginTxWithOptions(ctx context.Context, exec Executor, opts pgx.TxOptions, fn func(pgx.Tx) error) error {
	if exec == nil {
		return ErrNilExecutor
	}
	switch h := exec.(type) {
	case SQLHandle:
		if h.db == nil || h.db.pool == nil {
			return ErrNilExecutor
		}
		return pgx.BeginTxFunc(ctx, h.db.pool, opts, fn)
	case *SQLHandle:
		if h == nil || h.db == nil || h.db.pool == nil {
			return ErrNilExecutor
		}
		return pgx.BeginTxFunc(ctx, h.db.pool, opts, fn)
	default:
		if runner, ok := exec.(interface {
			BeginTxWithOptions(ctx context.Context, opts pgx.TxOptions, fn func(pgx.Tx) error) error
		}); ok {
			return runner.BeginTxWithOptions(ctx, opts, fn)
		}
		return exec.Transaction(ctx, fn)
	}
}

func sqlHandleDB(exec Executor) *DB {
	switch h := exec.(type) {
	case SQLHandle:
		return h.db
	case *SQLHandle:
		if h == nil {
			return nil
		}
		return h.db
	default:
		return nil
	}
}

// WriterLeaseInfo subscribes to writer-lease renewal notifications before reading the current
// binding so a renewal racing a failed write cannot be missed. A notification is only a hint;
// writes still verify the epoch in PostgreSQL. Returns zero values when exec is not backed by
// a *DB or has no bound lease (probation returns the epoch with zero takeBackFrom and expires).
func WriterLeaseInfo(exec Executor) (epoch, takeBackFrom int64, expires time.Time, renewed <-chan struct{}) {
	d := sqlHandleDB(exec)
	if d == nil {
		return 0, 0, time.Time{}, nil
	}
	ch := d.writerRenewed.Load()
	for ch == nil {
		next := make(chan struct{})
		if d.writerRenewed.CompareAndSwap(nil, &next) {
			ch = &next
		} else {
			ch = d.writerRenewed.Load()
		}
	}
	l := d.writerLease.Load()
	if l == nil {
		return 0, 0, time.Time{}, *ch
	}
	if l.Probation {
		return l.Epoch, 0, time.Time{}, *ch
	}
	return l.Epoch, l.takeBackFrom, l.ExpiresAt, *ch
}

// CheckWriterLeaseEpochTx verifies inside tx that exec's currently bound manager writer lease
// (if any) is live in PostgreSQL, optionally pinning it to expectedEpoch when expectedEpoch != 0.
// When expectedEpoch == 0 and no lease is bound, it succeeds without a query; when expectedEpoch != 0
// and no lease is bound or the bound lease epoch differs, it returns ErrWriterLeaseLost.
// Nil or detached SQLHandle executors fail closed with ErrNilExecutor.
func CheckWriterLeaseEpochTx(ctx context.Context, exec Executor, tx pgx.Tx, expectedEpoch int64) error {
	if exec == nil {
		return ErrNilExecutor
	}
	switch h := exec.(type) {
	case SQLHandle:
		if h.db == nil || h.db.pool == nil {
			return ErrNilExecutor
		}
		return h.db.checkWriterLeaseEpochTx(ctx, tx, expectedEpoch)
	case *SQLHandle:
		if h == nil || h.db == nil || h.db.pool == nil {
			return ErrNilExecutor
		}
		return h.db.checkWriterLeaseEpochTx(ctx, tx, expectedEpoch)
	default:
		w, ok := tx.(*writerTx)
		if !ok || w.db == nil {
			if expectedEpoch != 0 {
				return ErrWriterLeaseLost
			}
			return nil
		}
		return w.db.checkWriterLeaseEpochTx(ctx, tx, expectedEpoch)
	}
}

func (d *DB) checkWriterLeaseEpochTx(ctx context.Context, tx pgx.Tx, expectedEpoch int64) error {
	lease := d.writerLease.Load()
	if expectedEpoch != 0 && (lease == nil || lease.Epoch != expectedEpoch) {
		return ErrWriterLeaseLost
	}
	return d.checkWriterLeaseTx(ctx, tx, lease)
}

// CheckProjectionWriterTx verifies inside tx that the manager writer lease captured when tx was
// opened is still live in PostgreSQL, preserving checkProjectionWriter semantics (deduplicated
// through writerTx.checked, no-op on non-writerTx, HubSet, or unleased DBs).
func CheckProjectionWriterTx(ctx context.Context, tx pgx.Tx) error {
	return checkProjectionWriter(ctx, tx)
}

// VerifyWriterLease checks that exec's manager writer lease (when configured on a non-HubSet *DB)
// is still valid, opening a transaction only when a lease is bound. Callers use it as a pre-write
// fence before mutating remote node files or triggering fleet resyncs. A nil or detached SQLHandle
// fails closed with ErrNilExecutor.
func VerifyWriterLease(ctx context.Context, exec Executor) error {
	if exec == nil {
		return ErrNilExecutor
	}
	switch h := exec.(type) {
	case SQLHandle:
		if h.db == nil || h.db.pool == nil {
			return ErrNilExecutor
		}
		if h.db.sets == HubSet || h.db.writerLease.Load() == nil {
			return nil
		}
		return h.db.Transaction(ctx, func(tx pgx.Tx) error {
			return checkProjectionWriter(ctx, tx)
		})
	case *SQLHandle:
		if h == nil || h.db == nil || h.db.pool == nil {
			return ErrNilExecutor
		}
		if h.db.sets == HubSet || h.db.writerLease.Load() == nil {
			return nil
		}
		return h.db.Transaction(ctx, func(tx pgx.Tx) error {
			return checkProjectionWriter(ctx, tx)
		})
	default:
		return exec.Transaction(ctx, func(tx pgx.Tx) error {
			return checkProjectionWriter(ctx, tx)
		})
	}
}
