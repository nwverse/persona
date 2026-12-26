package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Persisted states of a hub_fast_sends durable user-message entry.
const (
	FastSendStateQueued     = "queued"
	FastSendStateDelivering = "delivering"
	FastSendStateDone       = "done"
	FastSendStateFailed     = "failed"
	FastSendStateLater      = "later"
	FastSendStateUnknown    = "unknown"
)

// FastSend is one durably persisted user message awaiting or completing asynchronous FIFO delivery.
type FastSend struct {
	Seq         int64
	ClientMsgID string
	MachineID   string
	SessionID   string
	Payload     json.RawMessage
	Meta        json.RawMessage
	State       string
	Attempts    int
	NextRetryAt time.Time
	LastError   string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// FastSendSession identifies one session queue with pending fast-send entries.
type FastSendSession struct {
	MachineID string
	SessionID string
}

const enqueueFastSendSQL = `WITH ins AS (
	INSERT INTO hub_fast_sends (client_msg_id, machine_id, session_id, payload, meta, state)
	VALUES ($1, $2, $3, $4, $5, 'queued')
	ON CONFLICT (client_msg_id) DO NOTHING
	RETURNING seq, true AS inserted
)
SELECT seq, inserted FROM ins
UNION ALL
SELECT seq, false AS inserted
FROM hub_fast_sends
WHERE client_msg_id = $1 AND NOT EXISTS (SELECT 1 FROM ins)`

// EnqueueFastSend atomically persists a user message on the dedicated send pool.
// Duplicate client_msg_id writes return inserted=false with the existing sequence number.
func (d *DB) EnqueueFastSend(ctx context.Context, s FastSend) (int64, bool, error) {
	ctx = Send(ctx)
	meta := s.Meta
	if len(meta) == 0 {
		meta = json.RawMessage(`{}`)
	}
	for range 4 {
		var seq int64
		var inserted bool
		err := d.pool.QueryRow(ctx, enqueueFastSendSQL, s.ClientMsgID, s.MachineID, s.SessionID, s.Payload, meta).Scan(&seq, &inserted)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return 0, false, err
		}
		return seq, inserted, nil
	}
	return 0, false, pgx.ErrNoRows
}

// HasFastSend reports whether client_msg_id is already persisted in hub_fast_sends.
func (d *DB) HasFastSend(ctx context.Context, clientMsgID string) (bool, error) {
	var exists bool
	err := d.pool.QueryRow(Send(ctx), `SELECT EXISTS (SELECT 1 FROM hub_fast_sends WHERE client_msg_id = $1)`, clientMsgID).Scan(&exists)
	return exists, err
}

// ClaimNextFastSend claims the oldest unfinished row for (machineID, sessionID) in strict FIFO order.
// If the head row is waiting for backoff, it returns (nil, &nextRetryAt, nil) without letting newer rows overtake it.
func (d *DB) ClaimNextFastSend(ctx context.Context, machineID, sessionID string, now time.Time) (*FastSend, *time.Time, error) {
	ctx = Send(ctx)
	tx, err := d.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback(context.Background())

	var head FastSend
	err = tx.QueryRow(ctx, `SELECT seq, client_msg_id, machine_id, session_id, payload, meta, state, attempts, next_retry_at, last_error, created_at, updated_at
		FROM hub_fast_sends
		WHERE machine_id = $1 AND session_id = $2 AND state IN ('queued', 'delivering')
		ORDER BY seq ASC
		LIMIT 1
		FOR UPDATE`, machineID, sessionID).Scan(
		&head.Seq, &head.ClientMsgID, &head.MachineID, &head.SessionID, &head.Payload, &head.Meta,
		&head.State, &head.Attempts, &head.NextRetryAt, &head.LastError, &head.CreatedAt, &head.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if head.State != FastSendStateQueued {
		wait := now.Add(250 * time.Millisecond)
		return nil, &wait, nil
	}
	if head.NextRetryAt.After(now) {
		wait := head.NextRetryAt
		return nil, &wait, nil
	}
	err = tx.QueryRow(ctx, `UPDATE hub_fast_sends
		SET state = 'delivering', attempts = attempts + 1, updated_at = now()
		WHERE client_msg_id = $1 AND state = 'queued'
		RETURNING state, attempts, updated_at`, head.ClientMsgID).Scan(&head.State, &head.Attempts, &head.UpdatedAt)
	if err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, nil, err
	}
	return &head, nil, nil
}

// RequeueFastSend returns a delivering entry to queued with its next retry timestamp and last error.
func (d *DB) RequeueFastSend(ctx context.Context, clientMsgID string, nextRetryAt time.Time, lastErr string) error {
	_, err := d.pool.Exec(Send(ctx), `UPDATE hub_fast_sends
		SET state = 'queued', next_retry_at = $2, last_error = $3, updated_at = now()
		WHERE client_msg_id = $1 AND state = 'delivering'`, clientMsgID, nextRetryAt, lastErr)
	return err
}

// FinishFastSend marks a persisted send entry with its terminal state (done, failed, later, or unknown).
func (d *DB) FinishFastSend(ctx context.Context, clientMsgID, state, lastErr string) error {
	_, err := d.pool.Exec(Send(ctx), `UPDATE hub_fast_sends
		SET state = $2, last_error = $3, updated_at = now()
		WHERE client_msg_id = $1 AND state IN ('queued', 'delivering')`, clientMsgID, state, lastErr)
	return err
}

// RecoverFastSends reconciles any rows left in delivering by a prior process crash against sent_messages so
// pre-delivery rows resume while mid-RPC rows never deliver twice, and returns every session with queued work.
func (d *DB) RecoverFastSends(ctx context.Context) ([]FastSendSession, error) {
	ctx = Send(ctx)
	tx, err := d.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.Background())

	if _, err := tx.Exec(ctx, `UPDATE hub_fast_sends f
		SET state = CASE s.state
			WHEN 'delivered' THEN 'done'
			WHEN 'later' THEN 'later'
			ELSE 'unknown'
		END,
		updated_at = now()
		FROM sent_messages s
		WHERE f.state = 'delivering' AND s.client_msg_id = f.client_msg_id`); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE sent_messages s
		SET state = 'unknown'
		FROM hub_fast_sends f
		WHERE f.client_msg_id = s.client_msg_id AND f.state = 'unknown' AND s.state = 'sending'`); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE hub_fast_sends
		SET state = 'queued', next_retry_at = now(), updated_at = now()
		WHERE state = 'delivering'`); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT DISTINCT machine_id, session_id
		FROM hub_fast_sends
		WHERE state = 'queued'
		ORDER BY machine_id, session_id`)
	if err != nil {
		return nil, err
	}
	sessions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (FastSendSession, error) {
		var s FastSendSession
		return s, row.Scan(&s.MachineID, &s.SessionID)
	})
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return sessions, nil
}

// PendingFastSendSessions lists distinct sessions that currently have queued fast-send rows.
func (d *DB) PendingFastSendSessions(ctx context.Context) ([]FastSendSession, error) {
	rows, err := d.pool.Query(Send(ctx), `SELECT DISTINCT machine_id, session_id
		FROM hub_fast_sends
		WHERE state = 'queued'
		ORDER BY machine_id, session_id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (FastSendSession, error) {
		var s FastSendSession
		return s, row.Scan(&s.MachineID, &s.SessionID)
	})
}
