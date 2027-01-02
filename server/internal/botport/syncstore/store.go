// Package syncstore persists Lark user sync cursors, deduplication index records,
// and outbox rows in PostgreSQL over the domain-neutral db.Executor seam and the
// shared capability_owners transaction methods on *db.DB.
//
//persona:layer application
package syncstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// The Lark user sync's tables (migrations/manager/20261125053132_lark_sync.sql; internal/modules/lark/larksync): each
// binding's cursors, the dedup index across bindings and the outbox the knowledge base's larksync connector reads.
// A run is committed in one transaction (CommitLarkSyncRun), so content, cursors and index move together or not at all.

// OutboxRow is one row of the outbox: a chat batch (Kind "chat") or a document (Kind "doc"), its payload the
// JSON the connector hands the knowledge base as it is.
type OutboxRow = larksyncwire.OutboxRow

// Outbox kinds.
const (
	OutboxChat = larksyncwire.OutboxChat
	OutboxDoc  = larksyncwire.OutboxDoc
)

// capabilityOwner is the minimal capability_owners transaction seam already satisfied
// by *db.DB (CapabilityTenure, AsCapabilityOwner, ChangeCapabilityOwner).
type capabilityOwner interface {
	CapabilityTenure(ctx context.Context, capability string) (capabilitywire.Tenure, error)
	AsCapabilityOwner(ctx context.Context, capability string, held capabilitywire.Tenure, write func(pgx.Tx) error) error
	ChangeCapabilityOwner(ctx context.Context, capability string, held capabilitywire.Tenure, to capabilitywire.Owner, extension capabilitywire.SuccessorID, write func(pgx.Tx) error) (capabilitywire.Tenure, error)
}

// Store owns PostgreSQL persistence for lark_sync_cursors, lark_sync_index, and
// lark_sync_outbox without adding domain methods to *db.DB.
type Store struct {
	exec  db.Executor
	owner capabilityOwner
}

var (
	_ larksyncwire.Store       = (*Store)(nil)
	_ larksyncwire.SwitchStore = (*Store)(nil)
)

// New builds a Store over any db.Executor implementation. When exec also implements
// the capability-owner methods (or wraps a *db.DB via StoreOf / NewFromDB), owner
// operations delegate to it; otherwise they execute the equivalent capability_owners
// SQL over exec so custom db.Executor implementations work seamlessly too.
func New(exec db.Executor) *Store {
	if exec == nil {
		return &Store{}
	}
	if h, ok := exec.(*db.SQLHandle); ok {
		if h == nil {
			return &Store{}
		}
		exec = *h
	} else if rv := reflect.ValueOf(exec); rv.Kind() == reflect.Pointer && rv.IsNil() {
		return &Store{}
	}
	owner, _ := exec.(capabilityOwner)
	return &Store{exec: exec, owner: owner}
}

// NewFromDB wraps database through db.NewExecutor so every statement and snapshot
// uses the guarded pool, role bulkheads, and manager writer-lease fence, while
// capability-owner transactions delegate to database's existing exported methods.
func NewFromDB(database *db.DB) *Store {
	if database == nil {
		return &Store{}
	}
	return &Store{
		exec:  db.NewExecutor(database),
		owner: database,
	}
}

// StoreOf returns raw when it already exposes a *Store or, when raw is a
// non-nil *db.DB, db.SQLHandle, or db.Executor (or embeds *db.DB / exposes
// SyncStoreHandle), adapts it to a *Store. Returns nil when raw cannot provide
// a Lark sync store.
func StoreOf(raw any) *Store {
	if raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case *Store:
		return v
	case *db.DB:
		if v == nil {
			return nil
		}
		return NewFromDB(v)
	case db.SQLHandle:
		return New(v)
	case *db.SQLHandle:
		if v == nil {
			return nil
		}
		return New(v)
	}
	if p, ok := raw.(interface{ SyncStoreHandle() *Store }); ok {
		return p.SyncStoreHandle()
	}
	if exec, ok := raw.(db.Executor); ok && exec != nil {
		if rv := reflect.ValueOf(exec); rv.Kind() == reflect.Pointer && rv.IsNil() {
			return nil
		}
		if owner, ok := raw.(capabilityOwner); ok {
			return &Store{exec: exec, owner: owner}
		}
		return New(exec)
	}
	if embedded := embeddedDB(raw); embedded != nil {
		return NewFromDB(embedded)
	}
	return nil
}

// embeddedDB extracts a non-nil embedded *db.DB from a struct (or pointer to struct)
// wrapper that embeds *db.DB without declaring its own SyncStoreHandle / db.Executor.
func embeddedDB(raw any) *db.DB {
	rv := reflect.ValueOf(raw)
	if !rv.IsValid() {
		return nil
	}
	if rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return nil
		}
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Struct {
		return nil
	}
	rt := rv.Type()
	dbPtrType := reflect.TypeFor[*db.DB]()
	for i := range rt.NumField() {
		f := rt.Field(i)
		if !f.Anonymous {
			continue
		}
		fv := rv.Field(i)
		if f.Type == dbPtrType && !fv.IsNil() {
			// Struct wrapper may be unexported; read via reflect without panicking on unexported fields.
			if fv.CanInterface() {
				if d, ok := fv.Interface().(*db.DB); ok && d != nil {
					return d
				}
			}
		}
	}
	return nil
}

// Resolve returns raw as a T when raw already implements T, else adapts raw via
// StoreOf and asserts T on the resulting *Store. It preserves custom test fakes
// and wrappers while seamlessly adapting raw *db.DB / db.SQLHandle stores.
func Resolve[T any](raw any) (T, bool) {
	var zero T
	if raw == nil {
		return zero, false
	}
	if rv := reflect.ValueOf(raw); rv.Kind() == reflect.Pointer && rv.IsNil() {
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

func (s *Store) executor() (db.Executor, error) {
	if s == nil || s.exec == nil {
		return nil, db.ErrNilExecutor
	}
	if h, ok := s.exec.(*db.SQLHandle); ok {
		if h == nil {
			return nil, db.ErrNilExecutor
		}
		return *h, nil
	}
	return s.exec, nil
}

func (s *Store) capabilityOwner() (capabilityOwner, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	if s.owner != nil {
		return s.owner, nil
	}
	return execCapabilityOwner{exec: exec}, nil
}

type execCapabilityOwner struct {
	exec db.Executor
}

func (o execCapabilityOwner) CapabilityTenure(ctx context.Context, capability string) (capabilitywire.Tenure, error) {
	var held capabilitywire.Tenure
	err := o.exec.QueryRow(ctx, `SELECT owner, generation, CASE WHEN owner = $2 THEN extension_id ELSE '' END
		FROM capability_owners WHERE capability = $1`,
		capability, string(capabilitywire.OwnerExtension)).
		Scan(&held.Owner, &held.Generation, &held.Extension)
	if errors.Is(err, pgx.ErrNoRows) {
		return capabilitywire.FirstTenure(), nil
	}
	return held, err
}

func (o execCapabilityOwner) AsCapabilityOwner(ctx context.Context, capability string, held capabilitywire.Tenure, write func(pgx.Tx) error) error {
	return o.exec.Transaction(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO capability_owners (capability, owner, generation) VALUES ($1, $2, $3)
			ON CONFLICT (capability) DO NOTHING`, capability,
			string(capabilitywire.OwnerBuiltin), capabilitywire.FirstTenure().Generation); err != nil {
			return err
		}
		var now capabilitywire.Tenure
		if err := tx.QueryRow(ctx, `SELECT owner, generation, CASE WHEN owner = $2 THEN extension_id ELSE '' END
			FROM capability_owners WHERE capability = $1 FOR SHARE`,
			capability, string(capabilitywire.OwnerExtension)).
			Scan(&now.Owner, &now.Generation, &now.Extension); err != nil {
			return err
		}
		if now != held {
			return capabilitywire.ErrNotOwner
		}
		return write(tx)
	})
}

func (o execCapabilityOwner) ChangeCapabilityOwner(ctx context.Context, capability string, held capabilitywire.Tenure, to capabilitywire.Owner, extension capabilitywire.SuccessorID, write func(pgx.Tx) error) (capabilitywire.Tenure, error) {
	next := capabilitywire.Tenure{Owner: to, Generation: held.Generation + 1, Extension: extension}
	err := o.exec.Transaction(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO capability_owners (capability, owner, generation) VALUES ($1, $2, $3)
			ON CONFLICT (capability) DO NOTHING`, capability,
			string(capabilitywire.OwnerBuiltin), capabilitywire.FirstTenure().Generation); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE capability_owners SET owner = $2, generation = $3, extension_id = $5, updated_at = now()
			WHERE capability = $1 AND owner <> $2 AND generation = $4`,
			capability, string(next.Owner), next.Generation, held.Generation, string(next.Extension))
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return capabilitywire.ErrNotOwner
		}
		return write(tx)
	})
	if err != nil {
		return capabilitywire.Tenure{}, err
	}
	return next, nil
}

// LarkSyncTenure is who has the sync now.
func (s *Store) LarkSyncTenure(ctx context.Context) (capabilitywire.Tenure, error) {
	owner, err := s.capabilityOwner()
	if err != nil {
		return capabilitywire.Tenure{}, err
	}
	return owner.CapabilityTenure(ctx, larksyncwire.CapabilitySync)
}

// asLarkSyncOwner runs write in a transaction in which the built-in has the sync under held, or refuses with
// capabilitywire.ErrNotOwner. The generic owner transaction (capability_owner.go) keeps the row locked until the
// transaction ends, so a change of owner waits for the writes that began before it, and those that begin after it
// are refused.
func (s *Store) asLarkSyncOwner(ctx context.Context, held capabilitywire.Tenure, write func(pgx.Tx) error) error {
	owner, err := s.capabilityOwner()
	if err != nil {
		return err
	}
	// Detached &db.DB{} must still fail closed with db.ErrNilExecutor before checking held.Owner.
	if err := checkExecutorAttached(s.exec); err != nil {
		return err
	}
	// The sync tables are written only by the built-in; the generic transaction itself is owner-neutral.
	if held.Owner != capabilitywire.OwnerBuiltin {
		return capabilitywire.ErrNotOwner
	}
	return owner.AsCapabilityOwner(ctx, larksyncwire.CapabilitySync, held, write)
}

// LarkSyncCursors are a binding's cursors by resource.
func (s *Store) LarkSyncCursors(ctx context.Context, binding string) (map[string]string, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	rows, err := exec.Query(ctx, `SELECT resource, cursor FROM lark_sync_cursors WHERE binding_key = $1`, binding)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var res, cur string
		if err := rows.Scan(&res, &cur); err != nil {
			return nil, err
		}
		out[res] = cur
	}
	return out, rows.Err()
}

// DeleteLarkSyncCursors drops a binding's cursors (the binding was removed: what it read stays in the knowledge base).
func (s *Store) DeleteLarkSyncCursors(ctx context.Context, held capabilitywire.Tenure, binding string) error {
	return s.asLarkSyncOwner(ctx, held, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM lark_sync_cursors WHERE binding_key = $1`, binding)
		return err
	})
}

// LarkSyncIndex looks up the index's records of keys; a key without one is absent from the map.
func (s *Store) LarkSyncIndex(ctx context.Context, keys []string) (map[string]larksyncwire.IndexRecord, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	out := map[string]larksyncwire.IndexRecord{}
	if len(keys) == 0 {
		// Fail closed on detached SQLHandle/DB (nil pool) even when keys is empty;
		// for a live handle with no keys, avoid a DB round-trip.
		if err := checkExecutorAttached(exec); err != nil {
			return nil, err
		}
		return out, nil
	}
	rows, err := exec.Query(ctx, `SELECT canonical_key, kind, revision, body_hash, sources, updated_at
		FROM lark_sync_index WHERE canonical_key = ANY($1)`, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		r, err := scanLarkSyncIndex(rows)
		if err != nil {
			return nil, err
		}
		out[r.Key] = r
	}
	return out, rows.Err()
}

func scanLarkSyncIndex(r pgx.Row) (larksyncwire.IndexRecord, error) {
	var rec larksyncwire.IndexRecord
	var sources []byte
	if err := r.Scan(&rec.Key, &rec.Kind, &rec.Revision, &rec.BodyHash, &sources, &rec.Updated); err != nil {
		return rec, err
	}
	if len(sources) > 0 {
		if err := json.Unmarshal(sources, &rec.Sources); err != nil {
			return rec, err
		}
	}
	return rec, nil
}

// CommitLarkSyncRun commits one binding's run at once: its cursors (upserted; resources not named keep theirs), the
// index records it staged (merged) and its outbox rows. held is the tenure the
// run began under. A failure leaves everything as it was.
func (s *Store) CommitLarkSyncRun(ctx context.Context, held capabilitywire.Tenure, binding string, cursors map[string]string, recs []larksyncwire.IndexRecord, outbox []OutboxRow) error {
	return s.asLarkSyncOwner(ctx, held, func(tx pgx.Tx) error {
		resources := make([]string, 0, len(cursors))
		for res := range cursors {
			resources = append(resources, res)
		}
		sort.Strings(resources) // one lock order whoever commits
		for _, res := range resources {
			if _, err := tx.Exec(ctx, `INSERT INTO lark_sync_cursors (binding_key, resource, cursor, updated_at) VALUES ($1, $2, $3, now())
				ON CONFLICT (binding_key, resource) DO UPDATE SET cursor = EXCLUDED.cursor, updated_at = now()`,
				binding, res, cursors[res]); err != nil {
				return err
			}
		}
		if err := mergeLarkSyncIndex(ctx, tx, recs); err != nil {
			return err
		}
		for _, row := range outbox {
			if row.Kind != OutboxChat && row.Kind != OutboxDoc {
				return errors.New("lark sync outbox: unknown kind " + string(row.Kind))
			}
			// Lark content can carry U+0000 (a message's text, a document's body), which jsonb refuses (SQLSTATE 22P05).
			// One such row would fail the whole run: its cursors would stay where they were, and every retry would read
			// the same content and fail again. The payload's strings are stored without it.
			payload, err := sanitizeJSONB("lark_sync_outbox "+row.CanonicalKey, []byte(row.Payload))
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO lark_sync_outbox (kind, canonical_key, payload) VALUES ($1, $2, $3)`,
				string(row.Kind), row.CanonicalKey, payload); err != nil {
				return err
			}
		}
		return nil
	})
}

// mergeLarkSyncIndex writes recs over the index rows of their keys, locked for the transaction: the sources are
// merged (larksyncwire.MergeSources) and the revision and body hash only ever move forward (larksyncwire.Decide), so
// two bindings committing the same content in either order end with the newest revision and both sources. A key without
// a row has nothing to lock, so its row is inserted first: of two transactions adding one key, the second waits there for
// the first to end and then merges into what it wrote. New keys, then stored ones, each in key order, so commits that
// overlap never wait for each other in a circle.
func mergeLarkSyncIndex(ctx context.Context, tx pgx.Tx, recs []larksyncwire.IndexRecord) error {
	if len(recs) == 0 {
		return nil
	}
	byKey := map[string]larksyncwire.IndexRecord{}
	for _, r := range recs {
		if r.Key == "" {
			continue
		}
		if have, ok := byKey[r.Key]; ok {
			r = mergeLarkSyncRecord(have, true, r)
		}
		byKey[r.Key] = r
	}
	keys := make([]string, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	added, err := tx.Query(ctx, `INSERT INTO lark_sync_index (canonical_key) SELECT k FROM unnest($1::text[]) AS k ORDER BY k
		ON CONFLICT (canonical_key) DO NOTHING RETURNING canonical_key`, keys)
	if err != nil {
		return err
	}
	fresh, err := pgx.CollectRows(added, pgx.RowTo[string])
	if err != nil {
		return err
	}
	isNew := make(map[string]bool, len(fresh))
	for _, k := range fresh {
		isNew[k] = true
	}
	rows, err := tx.Query(ctx, `SELECT canonical_key, kind, revision, body_hash, sources, updated_at
		FROM lark_sync_index WHERE canonical_key = ANY($1) ORDER BY canonical_key FOR UPDATE`, keys)
	if err != nil {
		return err
	}
	old := map[string]larksyncwire.IndexRecord{}
	for rows.Next() {
		r, err := scanLarkSyncIndex(rows)
		if err != nil {
			rows.Close()
			return err
		}
		old[r.Key] = r
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, k := range keys {
		r := mergeLarkSyncRecord(old[k], !isNew[k], byKey[k])
		sources, err := marshalJSONB("lark_sync_index "+k, r.Sources) // jsonb too: no U+0000 (CommitLarkSyncRun)
		if err != nil {
			return err
		}
		if r.Sources == nil {
			sources = []byte(`[]`)
		}
		if _, err := tx.Exec(ctx, `UPDATE lark_sync_index SET kind = $2, revision = $3, body_hash = $4, sources = $5,
			updated_at = now() WHERE canonical_key = $1`,
			r.Key, r.Kind, r.Revision, r.BodyHash, sources); err != nil {
			return err
		}
	}
	return nil
}

// mergeLarkSyncRecord is the record to keep when add arrives for a key whose stored record is have (ok false: none).
func mergeLarkSyncRecord(have larksyncwire.IndexRecord, ok bool, add larksyncwire.IndexRecord) larksyncwire.IndexRecord {
	if !ok {
		return add
	}
	out := have
	switch larksyncwire.Decide(have, true, add.Revision, add.BodyHash) {
	case larksyncwire.DecideNewer:
		out.Revision, out.BodyHash = add.Revision, add.BodyHash
	case larksyncwire.DecideSame:
		if out.BodyHash == "" {
			out.BodyHash = add.BodyHash
		}
	}
	if out.Kind == "" {
		out.Kind = add.Kind
	}
	out.Sources = larksyncwire.MergeSources(have.Sources, add.Sources)
	return out
}

// LarkSyncOutboxAfter are the outbox rows of kind after the sequence after, oldest first, at most limit.
func (s *Store) LarkSyncOutboxAfter(ctx context.Context, kind larksyncwire.OutboxKind, after int64, limit int) ([]OutboxRow, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	if limit < 1 {
		limit = 100
	}
	rows, err := exec.Query(ctx, `SELECT seq, kind, canonical_key, payload, created_at FROM lark_sync_outbox
		WHERE kind = $1 AND seq > $2 ORDER BY seq LIMIT $3`, string(kind), after, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanLarkSyncOutbox)
}

// LarkSyncDocsSince are the newest 'doc' row of each canonical key written since since.
func (s *Store) LarkSyncDocsSince(ctx context.Context, since time.Time) ([]OutboxRow, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	rows, err := exec.Query(ctx, `SELECT DISTINCT ON (canonical_key) seq, kind, canonical_key, payload, created_at
		FROM lark_sync_outbox WHERE kind = 'doc' AND created_at >= $1 ORDER BY canonical_key, seq DESC`, since)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, scanLarkSyncOutbox)
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	return out, nil
}

func scanLarkSyncOutbox(r pgx.CollectableRow) (OutboxRow, error) {
	var o OutboxRow
	var payload []byte
	err := r.Scan(&o.Seq, &o.Kind, &o.CanonicalKey, &payload, &o.CreatedAt)
	o.Payload = payload
	return o, err
}

// PruneLarkSyncOutbox deletes the outbox rows written before before and says how many there were.
func (s *Store) PruneLarkSyncOutbox(ctx context.Context, held capabilitywire.Tenure, before time.Time) (n int64, err error) {
	err = s.asLarkSyncOwner(ctx, held, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM lark_sync_outbox WHERE created_at < $1`, before)
		n = tag.RowsAffected()
		return err
	})
	return n, err
}

// checkExecutorAttached detects a detached db.SQLHandle (zero value or backed by
// &db.DB{} with nil pool) without issuing any SQL statement on a live pool.
func checkExecutorAttached(exec db.Executor) error {
	if exec == nil {
		return db.ErrNilExecutor
	}
	if _, ok := exec.(db.SQLHandle); ok {
		// CheckWriterLeaseEpochTx returns ErrNilExecutor immediately when h.db == nil
		// or h.db.pool == nil; for an attached DB with expectedEpoch == 0, check
		// WriterLeaseInfo first so we only invoke CheckWriterLeaseEpochTx when no
		// lease is bound (zero SQL on live unleased DBs; leased DBs always have a pool).
		epoch, _, _, renewed := db.WriterLeaseInfo(exec)
		if renewed == nil {
			return db.ErrNilExecutor
		}
		if epoch != 0 {
			return nil
		}
		return db.CheckWriterLeaseEpochTx(context.Background(), exec, nil, 0)
	}
	return nil
}

// sanitizeJSONB ensures raw contains no raw 0x00 bytes or JSON \u0000 / \U0000 NUL
// escapes in string values before writing to PostgreSQL JSONB (which rejects U+0000
// with SQLSTATE 22P05). Object keys containing NUL fail closed with db.ErrSettingJSONBNULKey.
// Semantics are identical to internal/db/settings_jsonb_nul.go.
func sanitizeJSONB(key string, raw []byte) ([]byte, error) {
	if len(raw) == 0 {
		return raw, nil
	}
	if bytes.IndexByte(raw, 0) < 0 &&
		!bytes.Contains(raw, []byte("\\u0000")) &&
		!bytes.Contains(raw, []byte("\\U0000")) {
		return raw, nil
	}

	out := make([]byte, 0, len(raw))
	i := 0
	for i < len(raw) {
		b := raw[i]
		if b == 0 {
			// Strip stray raw NUL outside strings.
			i++
			continue
		}
		if b != '"' {
			out = append(out, b)
			i++
			continue
		}

		// Parse JSON string literal raw[i : end+1].
		start := i
		i++ // consume opening quote
		var cleaned []byte
		hasNUL := false
		for i < len(raw) {
			c := raw[i]
			if c == '\\' && i+1 < len(raw) {
				next := raw[i+1]
				if next == 0 {
					// Never skip a raw 0x00 that immediately follows a backslash.
					if !hasNUL {
						cleaned = append(cleaned, raw[start:i]...)
						hasNUL = true
					}
					cleaned = append(cleaned, c)
					i += 2
					continue
				}
				if (next == 'u' || (next == 'U' && !hasFourHex(raw, i+6))) &&
					i+5 < len(raw) &&
					raw[i+2] == '0' && raw[i+3] == '0' && raw[i+4] == '0' && raw[i+5] == '0' {
					if !hasNUL {
						cleaned = append(cleaned, raw[start:i]...)
						hasNUL = true
					}
					i += 6
					continue
				}
				// Preserve any other escape sequence (including \\, \", etc.) verbatim
				// so backslash parity is handled accurately.
				if hasNUL {
					cleaned = append(cleaned, c, next)
				}
				i += 2
				continue
			}
			if c == 0 {
				if !hasNUL {
					cleaned = append(cleaned, raw[start:i]...)
					hasNUL = true
				}
				i++
				continue
			}
			if hasNUL {
				cleaned = append(cleaned, c)
			}
			i++
			if c == '"' {
				break
			}
		}

		if hasNUL {
			// In JSON, a string token is an object key iff the first non-whitespace
			// byte following its closing quote is ':'.
			if nextNonSpaceIsColon(raw, i) {
				return nil, fmt.Errorf("%w (setting %q)", db.ErrSettingJSONBNULKey, key)
			}
			out = append(out, cleaned...)
		} else {
			out = append(out, raw[start:i]...)
		}
	}
	return out, nil
}

func nextNonSpaceIsColon(raw []byte, idx int) bool {
	for idx < len(raw) {
		switch raw[idx] {
		case ' ', '\t', '\r', '\n', 0:
			idx++
		case ':':
			return true
		default:
			return false
		}
	}
	return false
}

// marshalJSONB marshals v to JSON and strips NUL bytes from string values (or
// returns db.ErrSettingJSONBNULKey if an object key contains NUL) before
// persisting into PostgreSQL JSONB columns.
func marshalJSONB(key string, v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return sanitizeJSONB(key, raw)
}

func hasFourHex(raw []byte, idx int) bool {
	if idx+4 > len(raw) {
		return false
	}
	for _, b := range raw[idx : idx+4] {
		if !((b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')) {
			return false
		}
	}
	return true
}
