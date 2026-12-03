package db

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

const (
	systemEventRowsPerConversation = 32
	systemEventRowsPerManager      = 256
	systemEventBytesPerManager     = 64 << 20
)

// PutSystemEventPayload saves the complete payload before its reference can be
// delivered. All writers share the same retention transaction, including when
// two Manager processes have pools open on the database during an upgrade.
func (d *DB) PutSystemEventPayload(ctx context.Context, machine, session, id string, payload []byte) error {
	if machine == "" || session == "" || id == "" || len(payload) == 0 || len(payload) > systemEventBytesPerManager {
		return errors.New("invalid system event payload or recipient")
	}
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('assistant_event_payloads'))"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM assistant_event_payloads WHERE expires_at <= now()"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO assistant_event_payloads (machine_id, session_id, id, expires_at, payload)
			VALUES ($1, $2, $3, now() + interval '7 days', $4)
			ON CONFLICT (machine_id, session_id, id) DO NOTHING`, machine, session, id, payload); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM assistant_event_payloads WHERE (machine_id, session_id, id) IN (
			SELECT machine_id, session_id, id FROM assistant_event_payloads
			WHERE machine_id = $1 AND session_id = $2 ORDER BY seq DESC OFFSET $3
		)`, machine, session, systemEventRowsPerConversation); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM assistant_event_payloads WHERE (machine_id, session_id, id) IN (
			SELECT machine_id, session_id, id FROM (
				SELECT machine_id, session_id, id, row_number() OVER newest AS rows,
					sum(payload_bytes) OVER newest AS bytes
				FROM assistant_event_payloads WINDOW newest AS (ORDER BY seq DESC)
			) AS ranked WHERE rows > $1 OR bytes > $2
		)`, systemEventRowsPerManager, systemEventBytesPerManager)
		return err
	})
}

// SystemEventPayloadPage reads bytes under the caller's exact recipient key.
// Missing, expired and foreign payloads all return no row.
func (d *DB) SystemEventPayloadPage(ctx context.Context, machine, session, id string, offset, limit int) ([]byte, error) {
	var body []byte
	if offset < 0 || offset >= systemEventBytesPerManager {
		return nil, nil
	}
	err := d.QueryRow(ctx, `SELECT substring(payload FROM $4::integer + 1 FOR $5)
		FROM assistant_event_payloads
		WHERE machine_id = $1 AND session_id = $2 AND id = $3
		  AND expires_at > now() AND payload_bytes > $4`, machine, session, id, offset, limit).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return body, err
}

// PruneSystemEventPayloads also removes expired rows on an idle Manager.
func (d *DB) PruneSystemEventPayloads(ctx context.Context) error {
	_, err := d.pool.Exec(ctx, "DELETE FROM assistant_event_payloads WHERE expires_at <= now()")
	return err
}
