// Package stoplossstore persists stop-loss directives in PostgreSQL over the
// domain-neutral db.Executor seam.
//
//persona:layer application
package stoplossstore

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/stoploss"
)

const stopLossCols = `id,scope_kind,scope_target,action_kind,state,reason,created_by,cleared_by,revision,created_at,updated_at,expires_at,cleared_at`

const stopLossAdvisoryLockSQL = `SELECT pg_advisory_xact_lock(hashtextextended('stoploss_directives', 0))`

// Compile-time check that *Store satisfies stoploss.Store.
var _ stoploss.Store = (*Store)(nil)

// Store owns PostgreSQL persistence for stoploss_directives without expanding *db.DB.
type Store struct {
	exec db.Executor
}

// New builds a Store over any db.Executor implementation.
func New(exec db.Executor) *Store {
	if h, ok := exec.(*db.SQLHandle); ok {
		if h == nil {
			return &Store{}
		}
		return &Store{exec: *h}
	}
	return &Store{exec: exec}
}

// NewFromDB wraps database through db.NewExecutor so every statement and
// transaction uses the guarded pool, role bulkheads, and manager writer-lease
// fence.
func NewFromDB(database *db.DB) *Store {
	return New(db.NewExecutor(database))
}

// StopLossStoreHandle returns s so Store wrappers and embedded stores satisfy
// StoreOf without reflection.
func (s *Store) StopLossStoreHandle() *Store { return s }

// StoreOf returns raw when it already exposes a *Store or, when raw is a
// non-nil *db.DB, db.SQLHandle, db.Executor, or struct wrapper embedding *db.DB,
// adapts it to a *Store. Returns nil when raw cannot provide a stop-loss store.
func StoreOf(raw any) *Store {
	if raw == nil || isTypedNil(raw) {
		return nil
	}
	switch v := raw.(type) {
	case *Store:
		return v
	case *db.DB:
		return NewFromDB(v)
	case db.SQLHandle:
		return New(v)
	case *db.SQLHandle:
		return New(v)
	}
	if p, ok := raw.(interface{ StopLossStoreHandle() *Store }); ok {
		return p.StopLossStoreHandle()
	}
	if exec, ok := raw.(db.Executor); ok && exec != nil {
		return New(exec)
	}
	if embedded := embeddedDB(raw); embedded != nil {
		return NewFromDB(embedded)
	}
	return nil
}

// Resolve returns raw as a T when raw already implements T (rejecting nil and
// typed-nil values), else adapts raw via StoreOf and asserts T on the resulting
// *Store. It preserves custom test fakes and wrappers while seamlessly adapting
// raw *db.DB / db.SQLHandle / embedded-*db.DB stores.
func Resolve[T any](raw any) (T, bool) {
	var zero T
	if raw == nil || isTypedNil(raw) {
		return zero, false
	}
	if direct, ok := raw.(T); ok {
		return direct, true
	}
	if s := StoreOf(raw); s != nil {
		if v, ok := any(s).(T); ok {
			return v, true
		}
	}
	return zero, false
}

func isTypedNil(raw any) bool {
	rv := reflect.ValueOf(raw)
	if !rv.IsValid() {
		return true
	}
	switch rv.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
		return rv.IsNil()
	}
	return false
}

// embeddedDB recursively extracts a non-nil embedded *db.DB from a struct (or
// pointer to struct) wrapper that embeds *db.DB directly or through nested
// anonymous struct/interface fields without declaring StopLossStoreHandle /
// db.Executor.
func embeddedDB(raw any) *db.DB {
	return embeddedDBValue(reflect.ValueOf(raw), map[uintptr]struct{}{})
}

func embeddedDBValue(rv reflect.Value, seen map[uintptr]struct{}) *db.DB {
	if !rv.IsValid() {
		return nil
	}
	dbPtrType := reflect.TypeFor[*db.DB]()
	for rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			return nil
		}
		if rv.Kind() == reflect.Pointer {
			ptr := rv.Pointer()
			if _, ok := seen[ptr]; ok {
				return nil
			}
			seen[ptr] = struct{}{}
			if rv.Type() == dbPtrType && rv.CanInterface() {
				if d, ok := rv.Interface().(*db.DB); ok && d != nil {
					return d
				}
			}
		}
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Struct {
		return nil
	}
	rt := rv.Type()
	for i := range rt.NumField() {
		f := rt.Field(i)
		if !f.Anonymous {
			continue
		}
		fv := rv.Field(i)
		if f.Type == dbPtrType {
			if !fv.IsNil() && fv.CanInterface() {
				if d, ok := fv.Interface().(*db.DB); ok && d != nil {
					return d
				}
			}
			continue
		}
		if d := embeddedDBValue(fv, seen); d != nil {
			return d
		}
	}
	return nil
}

func (s *Store) executor() (db.Executor, error) {
	if s == nil || s.exec == nil {
		return nil, db.ErrNilExecutor
	}
	switch h := s.exec.(type) {
	case db.SQLHandle:
		if !h.Attached() {
			return nil, db.ErrNilExecutor
		}
		return h, nil
	case *db.SQLHandle:
		if h == nil || !h.Attached() {
			return nil, db.ErrNilExecutor
		}
		return *h, nil
	}
	if isTypedNil(s.exec) {
		return nil, db.ErrNilExecutor
	}
	return s.exec, nil
}

func nullUTC(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC()
}

func clampLen(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes])
}

// stopLossTx wraps every stop-loss mutation in a writer-lease fenced transaction serialized on a
// table-scoped advisory transaction lock so stoploss_revision_seq values strictly match commit order.
func (s *Store) stopLossTx(ctx context.Context, fn func(context.Context, pgx.Tx) error) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	return exec.TransactionContext(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := db.CheckProjectionWriterTx(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, stopLossAdvisoryLockSQL); err != nil {
			return err
		}
		return fn(ctx, tx)
	})
}

func scanStopLossDirective(row pgx.Row) (proto.StopLossDirective, error) {
	var out proto.StopLossDirective
	var expiresAt, clearedAt sql.NullTime
	if err := row.Scan(
		&out.ID,
		&out.Scope,
		&out.Target,
		&out.Action,
		&out.State,
		&out.Reason,
		&out.CreatedBy,
		&out.ClearedBy,
		&out.Revision,
		&out.CreatedAt,
		&out.UpdatedAt,
		&expiresAt,
		&clearedAt,
	); err != nil {
		return proto.StopLossDirective{}, err
	}
	out.CreatedAt = out.CreatedAt.UTC()
	out.UpdatedAt = out.UpdatedAt.UTC()
	if expiresAt.Valid {
		out.ExpiresAt = expiresAt.Time.UTC()
	}
	if clearedAt.Valid {
		out.ClearedAt = clearedAt.Time.UTC()
	}
	return out, nil
}

// ActivateStopLossDirective inserts or reactivates a stop-loss directive, advancing stoploss_revision_seq
// once under advisory serialization and computing any relative expiry strictly against PostgreSQL clock_timestamp().
func (s *Store) ActivateStopLossDirective(ctx context.Context, req proto.StopLossDirective, ttlMillis int64) (proto.StopLossDirective, error) {
	var out proto.StopLossDirective
	err := s.stopLossTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		out, err = scanStopLossDirective(tx.QueryRow(ctx, `
INSERT INTO stoploss_directives (
	id, scope_kind, scope_target, action_kind, state, reason, created_by, cleared_by,
	revision, created_at, updated_at, expires_at, cleared_at
) VALUES (
	$1, $2, $3, $4, 'active', $5, $6, '',
	nextval('stoploss_revision_seq'), clock_timestamp(), clock_timestamp(),
	CASE
		WHEN $7::timestamptz IS NOT NULL THEN $7::timestamptz
		WHEN $8::bigint > 0 THEN clock_timestamp() + ($8::bigint * interval '1 millisecond')
		ELSE NULL
	END,
	NULL
)
ON CONFLICT (id) DO UPDATE SET
	scope_kind   = EXCLUDED.scope_kind,
	scope_target = EXCLUDED.scope_target,
	action_kind  = EXCLUDED.action_kind,
	state        = 'active',
	reason       = EXCLUDED.reason,
	created_by   = EXCLUDED.created_by,
	cleared_by   = '',
	revision     = EXCLUDED.revision,
	updated_at   = clock_timestamp(),
	expires_at   = EXCLUDED.expires_at,
	cleared_at   = NULL
RETURNING `+stopLossCols,
			clampLen(strings.TrimSpace(string(req.ID)), 128),
			string(req.Scope),
			clampLen(strings.TrimSpace(req.Target), 256),
			string(req.Action),
			clampLen(strings.TrimSpace(req.Reason), 512),
			clampLen(strings.TrimSpace(req.CreatedBy), 128),
			nullUTC(req.ExpiresAt),
			max(ttlMillis, 0),
		))
		return err
	})
	return out, err
}

// ClearStopLossDirective transitions an active, non-expired directive to cleared and advances
// stoploss_revision_seq. Already-cleared or already-expired directives are returned unmodified
// without mutating audit history or advancing revision.
func (s *Store) ClearStopLossDirective(ctx context.Context, id proto.StopLossDirectiveID, clearedBy string) (proto.StopLossDirective, bool, error) {
	if _, err := s.executor(); err != nil {
		return proto.StopLossDirective{}, false, err
	}
	cleanID := strings.TrimSpace(string(id))
	if cleanID == "" || len([]rune(cleanID)) > 128 {
		return proto.StopLossDirective{}, false, nil
	}
	var out proto.StopLossDirective
	found := false
	err := s.stopLossTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row, err := scanStopLossDirective(tx.QueryRow(ctx, `
UPDATE stoploss_directives
SET state      = 'cleared',
    cleared_by = $2,
    cleared_at = clock_timestamp(),
    revision   = nextval('stoploss_revision_seq'),
    updated_at = clock_timestamp()
WHERE id = $1
  AND state = 'active'
  AND (expires_at IS NULL OR expires_at > clock_timestamp())
RETURNING `+stopLossCols,
			cleanID,
			clampLen(strings.TrimSpace(clearedBy), 128),
		))
		if err == nil {
			out, found = row, true
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		// Check whether the row exists in an already-cleared or expired state without mutating it.
		existing, serr := scanStopLossDirective(tx.QueryRow(ctx, `
SELECT id, scope_kind, scope_target, action_kind,
       CASE WHEN state = 'active' AND expires_at IS NOT NULL AND expires_at <= clock_timestamp() THEN 'expired' ELSE state END,
       reason, created_by, cleared_by, revision, created_at, updated_at, expires_at, cleared_at
FROM stoploss_directives
WHERE id = $1`, cleanID))
		if errors.Is(serr, pgx.ErrNoRows) {
			return nil
		}
		if serr != nil {
			return serr
		}
		out, found = existing, true
		return nil
	})
	return out, found, err
}

// ExpireStopLossDirectives transitions active directives whose expires_at <= clock_timestamp() to expired
// and advances stoploss_revision_seq on each transitioned row.
func (s *Store) ExpireStopLossDirectives(ctx context.Context) (int64, error) {
	var affected int64
	err := s.stopLossTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE stoploss_directives
SET state      = 'expired',
    revision   = nextval('stoploss_revision_seq'),
    updated_at = clock_timestamp()
WHERE state = 'active'
  AND expires_at IS NOT NULL
  AND expires_at <= clock_timestamp()`)
		if err != nil {
			return err
		}
		affected = tag.RowsAffected()
		return nil
	})
	return affected, err
}

// ActiveStopLossSnapshot returns the authoritative monotonic revision and all currently active,
// non-expired stop-loss directives evaluated atomically inside a single REPEATABLE READ snapshot
// with a single clock_timestamp() instant.
func (s *Store) ActiveStopLossSnapshot(ctx context.Context) (proto.StopLossSnapshot, error) {
	exec, err := s.executor()
	if err != nil {
		return proto.StopLossSnapshot{}, err
	}
	var out proto.StopLossSnapshot
	err = db.BeginTxWithOptions(ctx, exec, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var rev int64
		var syncedAt time.Time
		if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(revision), 0), clock_timestamp() FROM stoploss_directives`).Scan(&rev, &syncedAt); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
SELECT `+stopLossCols+`
FROM stoploss_directives
WHERE state = 'active'
  AND (expires_at IS NULL OR expires_at > $1)
ORDER BY revision ASC, id ASC`, syncedAt)
		if err != nil {
			return err
		}
		defer rows.Close()
		var directives []proto.StopLossDirective
		for rows.Next() {
			item, err := scanStopLossDirective(rows)
			if err != nil {
				return err
			}
			rev = max(rev, item.Revision)
			directives = append(directives, item)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		out = proto.StopLossSnapshot{
			Revision:   rev,
			Directives: directives,
			SyncedAt:   syncedAt.UTC(),
		}
		return nil
	})
	if err != nil {
		return proto.StopLossSnapshot{}, err
	}
	return out, nil
}

// ListStopLossDirectives returns active directives (or all historical rows when includeAll is true)
// together with the current monotonic revision inside one atomic REPEATABLE READ snapshot.
func (s *Store) ListStopLossDirectives(ctx context.Context, includeAll bool, limit int) ([]proto.StopLossDirective, int64, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, 0, err
	}
	lim := min(cmp.Or(max(limit, 0), 100), 500)
	var items []proto.StopLossDirective
	var rev int64
	err = db.BeginTxWithOptions(ctx, exec, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var snapAt time.Time
		if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(revision), 0), clock_timestamp() FROM stoploss_directives`).Scan(&rev, &snapAt); err != nil {
			return err
		}
		var q string
		if includeAll {
			q = `
SELECT id, scope_kind, scope_target, action_kind,
       CASE WHEN state = 'active' AND expires_at IS NOT NULL AND expires_at <= $1 THEN 'expired' ELSE state END,
       reason, created_by, cleared_by, revision, created_at, updated_at, expires_at, cleared_at
FROM stoploss_directives
ORDER BY revision DESC, id ASC
LIMIT $2`
		} else {
			q = `
SELECT ` + stopLossCols + `
FROM stoploss_directives
WHERE state = 'active'
  AND (expires_at IS NULL OR expires_at > $1)
ORDER BY revision DESC, id ASC
LIMIT $2`
		}
		rows, err := tx.Query(ctx, q, snapAt, lim)
		if err != nil {
			return err
		}
		defer rows.Close()
		var collected []proto.StopLossDirective
		for rows.Next() {
			item, err := scanStopLossDirective(rows)
			if err != nil {
				return err
			}
			rev = max(rev, item.Revision)
			collected = append(collected, item)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		items = collected
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	return items, rev, nil
}
