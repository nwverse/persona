package db

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/codexwake"
)

// PutCodexWakeFence persists the active wake fence for one session.
func (d *DB) PutCodexWakeFence(ctx context.Context, row codexwake.FenceRecord) error {
	if row.Updated.IsZero() {
		row.Updated = time.Now().UTC()
	}
	_, err := d.pool.Exec(ctx, `INSERT INTO codex_wake_fences
	 (machine_id,session_id,fence_generation,expires_at,updated_at)
	 VALUES ($1,$2,$3,$4,$5)
	 ON CONFLICT (machine_id,session_id) DO UPDATE SET
	  fence_generation=EXCLUDED.fence_generation,
	  expires_at=EXCLUDED.expires_at,
	  updated_at=EXCLUDED.updated_at`,
		row.Machine, row.Session, row.Base, row.Expires, row.Updated)
	return err
}

// GetCodexWakeFence returns the session's active fence, if any row exists (callers check expiry).
func (d *DB) GetCodexWakeFence(ctx context.Context, machineID, sessionID string) (codexwake.FenceRecord, bool, error) {
	var row codexwake.FenceRecord
	err := d.pool.QueryRow(ctx, `SELECT machine_id, session_id, fence_generation, expires_at, updated_at
		FROM codex_wake_fences WHERE machine_id=$1 AND session_id=$2`, machineID, sessionID).Scan(
		&row.Machine, &row.Session, &row.Base, &row.Expires, &row.Updated)
	if errors.Is(err, pgx.ErrNoRows) {
		return codexwake.FenceRecord{}, false, nil
	}
	return row, err == nil, err
}

// DeleteCodexWakeFence removes the fence once the wait episode is clear.
func (d *DB) DeleteCodexWakeFence(ctx context.Context, machineID, sessionID string) error {
	_, err := d.pool.Exec(ctx, `DELETE FROM codex_wake_fences WHERE machine_id=$1 AND session_id=$2`, machineID, sessionID)
	return err
}
