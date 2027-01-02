// Package substore persists source subscriptions, dedup keys, and held items in
// PostgreSQL over the domain-neutral db.Executor seam.
//
//persona:layer application
package substore

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
)

type (
	// SubscriptionRow is one subscriptions row: Data is the subscription as internal/subscriptions keeps it.
	SubscriptionRow = connectorwire.SubscriptionRow
	// SubscriptionSeenRow is a dedup key a run adds.
	SubscriptionSeenRow = connectorwire.SubscriptionSeenRow
	// SubscriptionItemRow is an item a run holds for the destinations. Seq and CreatedAt are the stored row's (read
	// back by SubscriptionItems; a run's commit sets them itself).
	SubscriptionItemRow = connectorwire.SubscriptionItemRow
	// SubscriptionItemsQuery picks a subscription's held items: those stored at or after Since, after seq After, at most
	// Limit of them (none: all; oldest first, or the newest Limit when Newest), always returned in seq order. UIDs, when
	// set, picks only those (a things recipe's latest answer, #13637).
	SubscriptionItemsQuery = connectorwire.SubscriptionItemsQuery
)

// Store owns PostgreSQL persistence for subscriptions, subscription_seen, and
// subscription_items without expanding *db.DB.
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

// StoreOf returns raw when it already exposes a *Store or, when raw is a
// non-nil *db.DB, db.SQLHandle, or db.Executor, adapts it to a *Store.
// Returns nil when raw cannot provide a subscriptions store.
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
	if p, ok := raw.(interface{ SubStore() *Store }); ok {
		return p.SubStore()
	}
	if exec, ok := raw.(db.Executor); ok && exec != nil {
		return New(exec)
	}
	return nil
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

// Retention of subscription_seen, a subscription's.
const (
	subscriptionSeenKeep   = 5000
	subscriptionSeenMaxAge = 400 * 24 * time.Hour
)

const subscriptionCols = `id, connector, source, revision, data, lease_until, created_at, updated_at`

func scanSubscription(row pgx.Row) (SubscriptionRow, error) {
	var r SubscriptionRow
	err := row.Scan(&r.ID, &r.Connector, &r.Source, &r.Revision, &r.Data, &r.LeaseUntil, &r.CreatedAt, &r.UpdatedAt)
	return r, err
}

// Subscriptions lists every subscription, oldest first.
func (s *Store) Subscriptions(ctx context.Context) ([]SubscriptionRow, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	rows, err := exec.Query(ctx, `SELECT `+subscriptionCols+` FROM subscriptions ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SubscriptionRow
	for rows.Next() {
		r, err := scanSubscription(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Subscription is one subscription, nil when there is none with id.
func (s *Store) Subscription(ctx context.Context, id string) (*SubscriptionRow, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	r, err := scanSubscription(exec.QueryRow(ctx, `SELECT `+subscriptionCols+` FROM subscriptions WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// CreateSubscription adds a subscription.
func (s *Store) CreateSubscription(ctx context.Context, r SubscriptionRow) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	_, err = exec.Exec(ctx, `INSERT INTO subscriptions (`+subscriptionCols+`) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		r.ID, r.Connector, r.Source, r.Revision, r.Data, r.LeaseUntil, r.CreatedAt, r.UpdatedAt)
	return err
}

// UpdateSubscription writes r over the subscription if it is still at revision prev; false when it is not (or gone).
// The lease is left as it is.
func (s *Store) UpdateSubscription(ctx context.Context, r SubscriptionRow, prev int64) (bool, error) {
	exec, err := s.executor()
	if err != nil {
		return false, err
	}
	var updated bool
	err = exec.TransactionContext(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var old []byte
		err := tx.QueryRow(ctx, `SELECT data FROM subscriptions WHERE id = $1 AND revision = $2 FOR UPDATE`, r.ID, prev).Scan(&old)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		r.Data, err = subscriptionDataWithReceipts(old, r.Data)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE subscriptions SET connector = $2, source = $3, revision = $4, data = $5, updated_at = $6 WHERE id = $1`,
			r.ID, r.Connector, r.Source, r.Revision, r.Data, r.UpdatedAt)
		updated = err == nil
		return err
	})
	return updated && err == nil, err
}

// Merge only the alert-owned fields using Go's JSON decoder, which also reads
// the legacy subscription JSON strings Postgres cannot cast to jsonb.
func subscriptionDataWithReceipts(old, next []byte) ([]byte, error) {
	var saved struct {
		Keep map[string]json.RawMessage `json:"keep"`
	}
	if err := json.Unmarshal(old, &saved); err != nil {
		return nil, err
	}
	keys := []string{"last_sync_p0_at", "last_sync_p1_at"}
	var receipts map[string]json.RawMessage
	for _, key := range keys {
		if value := saved.Keep[key]; value != nil && string(value) != "null" {
			if receipts == nil {
				receipts = make(map[string]json.RawMessage)
			}
			receipts[key] = value
		}
	}
	if len(receipts) == 0 {
		return next, nil
	}
	var fields, keep map[string]json.RawMessage
	if err := json.Unmarshal(next, &fields); err != nil {
		return nil, err
	}
	if raw := fields["keep"]; raw != nil {
		if err := json.Unmarshal(raw, &keep); err != nil {
			return nil, err
		}
	}
	if keep == nil {
		keep = make(map[string]json.RawMessage)
	}
	maps.Copy(keep, receipts)
	raw, err := json.Marshal(keep)
	if err != nil {
		return nil, err
	}
	fields["keep"] = raw
	return json.Marshal(fields)
}

// UpdateSubscriptionWithPushes commits notification receipts and pending pushes
// without changing the subscription's revision or lease.
func (s *Store) UpdateSubscriptionWithPushes(ctx context.Context, id string, at time.Time, edit func(SubscriptionRow) ([]byte, []assistantwire.Notification, error)) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	return db.FencedWriteTx(ctx, exec, "manager_outbox", func(ctx context.Context, tx pgx.Tx) error {
		prior, err := scanSubscription(tx.QueryRow(ctx, `SELECT `+subscriptionCols+` FROM subscriptions WHERE id = $1 FOR UPDATE`, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		next, items, err := edit(prior)
		if err != nil || next == nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE subscriptions SET data = $2 WHERE id = $1`, id, next); err != nil {
			return err
		}
		return insertOutboxPushesTx(ctx, tx, at, items)
	})
}

func insertOutboxPushesTx(ctx context.Context, tx pgx.Tx, at time.Time, items []assistantwire.Notification) error {
	if len(items) == 0 {
		return nil
	}
	for _, item := range items {
		body, err := json.Marshal(item)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO manager_outbox (id, kind, body, created_at, card_source, card_owner)
			VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT (id) DO NOTHING`,
			item.ID, "push", body, at, "", ""); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `DELETE FROM manager_outbox WHERE kind = $1 AND seq <= (SELECT seq FROM manager_outbox WHERE kind = $1
		ORDER BY seq DESC OFFSET $2 LIMIT 1)`, "push", 1000)
	return err
}

// DeleteSubscription removes a subscription with its dedup keys and pending items.
func (s *Store) DeleteSubscription(ctx context.Context, id string) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	_, err = exec.Exec(ctx, `DELETE FROM subscriptions WHERE id = $1`, id)
	return err
}

// DeleteSubscriptionAt removes it only while it is still at revision prev.
func (s *Store) DeleteSubscriptionAt(ctx context.Context, id string, prev int64) (bool, error) {
	exec, err := s.executor()
	if err != nil {
		return false, err
	}
	tag, err := exec.Exec(ctx, `DELETE FROM subscriptions WHERE id = $1 AND revision = $2`, id, prev)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// LeaseSubscription holds id for a run until until, unless a run holds it past now; false when one does (or it is gone).
func (s *Store) LeaseSubscription(ctx context.Context, id string, now, until time.Time) (bool, error) {
	exec, err := s.executor()
	if err != nil {
		return false, err
	}
	tag, err := exec.Exec(ctx, `UPDATE subscriptions SET lease_until = $2 WHERE id = $1 AND (lease_until IS NULL OR lease_until <= $3)`,
		id, until, now)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// SubscriptionSeen says which of uids subscription id has seen.
func (s *Store) SubscriptionSeen(ctx context.Context, id string, uids []string) (map[string]bool, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	if len(uids) == 0 {
		return out, nil
	}
	rows, err := exec.Query(ctx, `SELECT uid FROM subscription_seen WHERE subscription_id = $1 AND uid = ANY($2)`, id, uids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			return nil, err
		}
		out[u] = true
	}
	return out, rows.Err()
}

// CommitSubscriptionRun writes a run of subscription id at once: after locking the subscription row, it inserts the
// candidate dedup keys and calls merge with the UIDs actually claimed so its data, new counts and items agree. The
// held items of read (uids) are marked seen, the old keys pruned, and the lease released. A subscription deleted
// meanwhile keeps nothing.
func (s *Store) CommitSubscriptionRun(ctx context.Context, id string, merge func(data []byte, revision int64, claimed map[string]bool) ([]byte, error),
	seen []SubscriptionSeenRow, items []SubscriptionItemRow, read []string, now time.Time) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	return exec.TransactionContext(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var data []byte
		var revision int64
		err := tx.QueryRow(ctx, `SELECT data, revision FROM subscriptions WHERE id = $1 FOR UPDATE`, id).Scan(&data, &revision)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		claimed := map[string]bool{}
		if len(seen) > 0 {
			uids, hashes := make([]string, len(seen)), make([]string, len(seen))
			for i, row := range seen {
				uids[i], hashes[i] = row.UID, row.ContentHash
			}
			rows, err := tx.Query(ctx, `INSERT INTO subscription_seen (subscription_id, uid, content_hash, first_seen_at)
				SELECT $1, u, h, $4 FROM unnest($2::text[], $3::text[]) AS t(u, h)
				ON CONFLICT (subscription_id, uid) DO NOTHING RETURNING uid`, id, uids, hashes, now)
			if err != nil {
				return err
			}
			for rows.Next() {
				var uid string
				if err := rows.Scan(&uid); err != nil {
					rows.Close()
					return err
				}
				claimed[uid] = true
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			candidates := make(map[string]bool, len(seen))
			for _, k := range seen {
				candidates[k.UID] = true
			}
			// Only candidate UIDs this transaction claimed may produce held items. Callers can still prefilter as a
			// read optimization, but that stale read is never authoritative across service processes. Low-level items
			// without a seen candidate keep their legacy behavior (including validation and rollback).
			fresh := make([]SubscriptionItemRow, 0, len(items))
			for _, it := range items {
				if !candidates[it.UID] || claimed[it.UID] {
					fresh = append(fresh, it)
				}
			}
			items = fresh
		}
		kept, err := merge(data, revision, claimed)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE subscriptions SET data = $2, lease_until = NULL WHERE id = $1`, id, kept); err != nil {
			return err
		}
		if len(items) > 0 {
			// One statement for the run's items: ORDER BY the array position keeps seq in the run's order.
			uids, datas := make([]string, len(items)), make([]string, len(items))
			for i, it := range items {
				uids[i], datas[i] = it.UID, string(it.Data)
			}
			if _, err := tx.Exec(ctx, `INSERT INTO subscription_items (subscription_id, uid, data, created_at)
				SELECT $1, u, d::json, $4 FROM unnest($2::text[], $3::text[]) WITH ORDINALITY AS t(u, d, n) ORDER BY n`,
				id, uids, datas, now); err != nil {
				return err
			}
		}
		if len(read) > 0 {
			// Held items read in the source since they were stored (#6176): their data says so; never unmarked.
			if _, err := tx.Exec(ctx, `UPDATE subscription_items SET data = jsonb_set(data::jsonb, '{seen}', 'true')::json
				WHERE subscription_id = $1 AND uid = ANY($2::text[]) AND (data->>'seen') IS DISTINCT FROM 'true'`, id, read); err != nil {
				return err
			}
		}
		if len(seen) > 0 {
			if _, err := tx.Exec(ctx, `DELETE FROM subscription_seen WHERE subscription_id = $1 AND (first_seen_at < $2 OR uid IN (
				SELECT uid FROM subscription_seen WHERE subscription_id = $1 ORDER BY first_seen_at DESC, uid OFFSET $3))`,
				id, now.Add(-subscriptionSeenMaxAge), subscriptionSeenKeep); err != nil {
				return err
			}
		}
		return nil
	})
}

// SubscriptionItems are the items held for subscription id that q picks, in seq order (#2039: the Inbox reads the
// newest of its window, the knowledge base pages on from its cursor).
func (s *Store) SubscriptionItems(ctx context.Context, id string, q SubscriptionItemsQuery) ([]SubscriptionItemRow, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	order := "ASC"
	if q.Newest {
		order = "DESC"
	}
	var limit *int // none: every one
	if q.Limit > 0 {
		limit = &q.Limit
	}
	var uids []string // none: every uid
	if q.UIDs != nil {
		uids = append([]string{}, q.UIDs...)
	}
	rows, err := exec.Query(ctx, `SELECT seq, uid, data, created_at FROM (
		SELECT seq, uid, data, created_at FROM subscription_items WHERE subscription_id = $1 AND seq > $2 AND created_at >= $3
		AND ($5::text[] IS NULL OR uid = ANY($5::text[]))
		ORDER BY seq `+order+` LIMIT $4::bigint) AS picked ORDER BY seq`, id, q.After, q.Since, limit, uids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SubscriptionItemRow
	for rows.Next() {
		var r SubscriptionItemRow
		if err := rows.Scan(&r.Seq, &r.UID, &r.Data, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SubscriptionItem is subscription id's held item uid, the newest stored if several are; nil when it holds none (a
// reply to its row looks up the item it answers, #6198).
func (s *Store) SubscriptionItem(ctx context.Context, id, uid string) (*SubscriptionItemRow, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	var r SubscriptionItemRow
	err = exec.QueryRow(ctx, `SELECT seq, uid, data, created_at FROM subscription_items WHERE subscription_id = $1 AND uid = $2
		ORDER BY seq DESC LIMIT 1`, id, uid).Scan(&r.Seq, &r.UID, &r.Data, &r.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// PruneSubscriptionItems removes subscription id's held items stored before before, except keep's: the destinations
// are past them. Their dedup keys stay in subscription_seen, so pulling them again keeps nothing. keep are the rows of
// a things recipe's latest answer, handed to the Inbox while they are in it however old (#13637).
func (s *Store) PruneSubscriptionItems(ctx context.Context, id string, before time.Time, keep []string) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	_, err = exec.Exec(ctx, `DELETE FROM subscription_items WHERE subscription_id = $1 AND created_at < $2
		AND NOT (uid = ANY($3::text[]))`, id, before, append([]string{}, keep...))
	return err
}
