package dispatchwaitpg

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistant/dispatchwaitwire"
)

// WakeSink is the assembly-owned delivery edge. The hub root Service implements it by resuming
// the waiting todo/turn through the existing agent-wait wake path. This package never imports the
// root assistant package, so the root entry stays the only place touching session/machine routing.
type WakeSink interface {
	DeliverDispatchWake(ctx context.Context, wake dispatchwaitwire.Wake) error
}

// WakeSinkFunc adapts a function to WakeSink.
type WakeSinkFunc func(ctx context.Context, wake dispatchwaitwire.Wake) error

// DeliverDispatchWake implements WakeSink.
func (f WakeSinkFunc) DeliverDispatchWake(ctx context.Context, wake dispatchwaitwire.Wake) error {
	if f == nil {
		return errors.New("dispatchwaitpg: nil wake sink")
	}
	return f(ctx, wake)
}

// maxClaimAttempts bounds a poison row before it stays visible for inspection; transient failures
// are retried by the next sweep.
const maxClaimAttempts = 64

type outboxRow struct {
	eventID    string
	key        string
	waitID     string
	todoID     string
	generation int
	outcome    string
	wakeAt     time.Time
	body       []byte
}

func (s *Store) claimOutbox(ctx context.Context, limit int) ([]outboxRow, error) {
	var rows []outboxRow
	err := s.db.Transaction(ctx, func(tx pgx.Tx) error {
		rs, err := tx.Query(ctx, `UPDATE dispatch_wait_wake_outbox o
			SET attempts = attempts + 1
			WHERE o.event_id IN (
				SELECT event_id FROM dispatch_wait_wake_outbox
				WHERE delivered_at IS NULL AND attempts < $2
				ORDER BY wake_at, event_id
				LIMIT $1
				FOR UPDATE SKIP LOCKED
			)
			RETURNING event_id, key, wait_id, todo_id, generation, outcome, wake_at, body`,
			limit, maxClaimAttempts)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var r outboxRow
			if err := rs.Scan(&r.eventID, &r.key, &r.waitID, &r.todoID, &r.generation,
				&r.outcome, &r.wakeAt, &r.body); err != nil {
				return err
			}
			rows = append(rows, r)
		}
		return rs.Err()
	})
	return rows, err
}

func (s *Store) markDelivered(ctx context.Context, eventID string) error {
	return s.db.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx,
			`UPDATE dispatch_wait_wake_outbox SET delivered_at=now(), last_error='' WHERE event_id=$1`,
			eventID)
		return err
	})
}

func (s *Store) markOutboxError(ctx context.Context, eventID, msg string) error {
	return s.db.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx,
			`UPDATE dispatch_wait_wake_outbox SET last_error=$2 WHERE event_id=$1`, eventID, clipMsg(msg))
		return err
	})
}

// DeliverPending claims and delivers due outbox wakes. Delivery is at-least-once: the sink and the
// hub resume entrypoint dedupe on wake.EventID, which the state machine makes stable. A failed
// delivery is recorded and retried later; the durable hit row is never rolled back by a failure.
func (s *Store) DeliverPending(ctx context.Context, sink WakeSink, limit int) (delivered int, err error) {
	if sink == nil {
		return 0, errors.New("dispatchwaitpg: wake sink is required")
	}
	if limit <= 0 {
		limit = 32
	}
	rows, err := s.claimOutbox(ctx, limit)
	if err != nil {
		return 0, err
	}
	for _, row := range rows {
		wake := dispatchwaitwire.Wake{
			Key: row.key, WaitID: dispatchwaitwire.WaitID(row.waitID),
			EventID: dispatchwaitwire.EventID(row.eventID), At: row.wakeAt, Outcome: row.outcome,
		}
		if len(row.body) > 0 {
			_ = json.Unmarshal(row.body, &wake)
		}
		if derr := sink.DeliverDispatchWake(ctx, wake); derr != nil {
			_ = s.markOutboxError(ctx, row.eventID, derr.Error())
			continue
		}
		if merr := s.markDelivered(ctx, row.eventID); merr != nil {
			return delivered, merr
		}
		delivered++
	}
	return delivered, nil
}

// PendingOutboxCount is a read-only health/verification helper.
func (s *Store) PendingOutboxCount(ctx context.Context) (int64, error) {
	var n int64
	err := s.db.Transaction(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx,
			`SELECT count(*) FROM dispatch_wait_wake_outbox WHERE delivered_at IS NULL`).Scan(&n)
	})
	return n, err
}

func clipMsg(s string) string {
	if len(s) > 500 {
		return s[:500]
	}
	return s
}
