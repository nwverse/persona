// Package boardstore persists the workspace workflow board, its activity
// journal, and machine workspace snapshots in PostgreSQL over the domain-neutral
// db.Executor seam.
//
//persona:layer application
package boardstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/workspaceboard"
)

// ErrWorkspaceBoardConflict reports an optimistic revision conflict on
// SaveWorkspaceBoard: callers must re-read the board state before retrying.
var ErrWorkspaceBoardConflict = errors.New("workspace board revision conflict")

// Store owns PostgreSQL persistence for workspace_board,
// workspace_board_activity, and workspace_snapshots without expanding *db.DB.
type Store struct {
	exec db.Executor
}

// New wraps database through db.NewExecutor so every statement and transaction
// uses the guarded pool, role bulkheads, and manager writer-lease fence.
func New(database *db.DB) *Store {
	return NewWithExecutor(db.NewExecutor(database))
}

// NewWithExecutor builds a Store over any db.Executor implementation.
func NewWithExecutor(exec db.Executor) *Store {
	return &Store{exec: exec}
}

func (s *Store) executor() (db.Executor, error) {
	if s == nil || s.exec == nil {
		return nil, db.ErrNilExecutor
	}
	return s.exec, nil
}

// seedWorkspaceBoard never overwrites an existing board, including under concurrent first reads.
func seedWorkspaceBoard(ctx context.Context, exec db.Executor) error {
	data, err := json.Marshal(workspaceboard.Default())
	if err != nil {
		return err
	}
	_, err = exec.Exec(ctx, `INSERT INTO workspace_board (id, revision, data) VALUES (true, 0, $1) ON CONFLICT (id) DO NOTHING`, data)
	return err
}

// WorkspaceBoard reads the board and seeds the default only when the row is missing, so reading an existing board is one
// statement (the web board polls it every 10 s). Concurrent first reads stay safe: the seed never overwrites, and every
// reader then returns the stored row.
func (s *Store) WorkspaceBoard(ctx context.Context) (workspaceboard.State, error) {
	exec, err := s.executor()
	if err != nil {
		return workspaceboard.State{}, err
	}
	state, err := readWorkspaceBoard(ctx, exec)
	if !errors.Is(err, pgx.ErrNoRows) {
		return state, err
	}
	if err := seedWorkspaceBoard(ctx, exec); err != nil {
		return workspaceboard.State{}, err
	}
	return readWorkspaceBoard(ctx, exec)
}

func readWorkspaceBoard(ctx context.Context, exec db.Executor) (workspaceboard.State, error) {
	var revision int64
	var data []byte
	if err := exec.QueryRow(ctx, `SELECT revision, data FROM workspace_board WHERE id = true`).Scan(&revision, &data); err != nil {
		return workspaceboard.State{}, err
	}
	return decodeWorkspaceBoard(revision, data)
}

// WorkspaceBoardInUse is whether the board was ever changed. Opening the page seeds an untouched board (revision 0),
// which does not count: before #2475 the board showed for everyone, so most hubs have that row.
func (s *Store) WorkspaceBoardInUse(ctx context.Context) (bool, error) {
	exec, err := s.executor()
	if err != nil {
		return false, err
	}
	var revision int64
	err = exec.QueryRow(ctx, `SELECT revision FROM workspace_board WHERE id = true`).Scan(&revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return revision > 0, err
}

func decodeWorkspaceBoard(revision int64, data []byte) (workspaceboard.State, error) {
	var s workspaceboard.State
	if err := json.Unmarshal(data, &s); err != nil {
		return workspaceboard.State{}, fmt.Errorf("decode workspace board: %w", err)
	}
	s.Revision = revision
	if s.Cards == nil {
		s.Cards = []workspaceboard.Card{}
	}
	if err := workspaceboard.Validate(s); err != nil {
		return workspaceboard.State{}, fmt.Errorf("stored workspace board: %w", err)
	}
	return s, nil
}

// SaveWorkspaceBoard commits a revision and its metadata journal together. A stale
// writer or a failed journal insert cannot change either document or history.
func (s *Store) SaveWorkspaceBoard(ctx context.Context, expected int64, next workspaceboard.State) (workspaceboard.State, error) {
	exec, err := s.executor()
	if err != nil {
		return workspaceboard.State{}, err
	}
	if expected < 0 || expected == math.MaxInt64 {
		return workspaceboard.State{}, fmt.Errorf("%w: invalid revision", workspaceboard.ErrInvalid)
	}
	next.Revision = expected + 1
	if next.Cards == nil {
		next.Cards = []workspaceboard.Card{}
	}
	if err := workspaceboard.Validate(next); err != nil {
		return workspaceboard.State{}, err
	}
	data, err := json.Marshal(next)
	if err != nil {
		return workspaceboard.State{}, err
	}
	if err := seedWorkspaceBoard(ctx, exec); err != nil {
		return workspaceboard.State{}, err
	}
	var result workspaceboard.State
	err = exec.Transaction(ctx, func(tx pgx.Tx) error {
		var revision int64
		var oldData []byte
		if err := tx.QueryRow(ctx, `SELECT revision, data FROM workspace_board WHERE id = true FOR UPDATE`).Scan(&revision, &oldData); err != nil {
			return err
		}
		if revision != expected {
			return ErrWorkspaceBoardConflict
		}
		previous, err := decodeWorkspaceBoard(revision, oldData)
		if err != nil {
			return err
		}
		changes := workspaceboard.ActivityChanges(previous, next)
		activity, err := json.Marshal(changes)
		if err != nil {
			return err
		}
		var at time.Time
		var saved []byte
		if err := tx.QueryRow(ctx, `UPDATE workspace_board SET revision = revision + 1, data = $2, updated_at = now()
  WHERE id = true AND revision = $1 RETURNING revision, data, updated_at`, expected, data).Scan(&revision, &saved, &at); err != nil {
			return err
		}
		summary := workspaceboard.ActivitySummaryFor(revision, at, changes)
		if _, err := tx.Exec(ctx, `INSERT INTO workspace_board_activity
  (revision, created_at, change_count, card_count, kinds, card_ids, changes, encoded_bytes)
  VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, revision, at, summary.ChangeCount, summary.CardCount, summary.Kinds, workspaceboard.ActivityCardIDs(changes), activity, len(activity)); err != nil {
			return err
		}
		// The board row lock serializes pruning with every write. Keep the newest
		// complete entry even when it alone exceeds the byte budget.
		if _, err := tx.Exec(ctx, `WITH retained AS (
    SELECT revision, row_number() OVER (ORDER BY revision DESC) AS position,
      sum(encoded_bytes) OVER (ORDER BY revision DESC) AS bytes
    FROM workspace_board_activity
  ) DELETE FROM workspace_board_activity WHERE revision IN (
    SELECT revision FROM retained WHERE position > 1 AND (position > $1 OR bytes > $2)
  )`, workspaceboard.ActivityRetentionLimit, workspaceboard.ActivityRetentionBytes); err != nil {
			return err
		}
		decoded, err := decodeWorkspaceBoard(revision, saved)
		if err != nil {
			return err
		}
		result = decoded
		return nil
	})
	if err != nil {
		return workspaceboard.State{}, err
	}
	return result, nil
}

// ListWorkspaceSnapshots loads cached workspace discovery snapshots ordered by machine_id.
func (s *Store) ListWorkspaceSnapshots(ctx context.Context) ([]db.WorkspaceSnapshotRow, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	rows, err := exec.Query(ctx, `SELECT machine_id, data, updated_at FROM workspace_snapshots ORDER BY machine_id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (db.WorkspaceSnapshotRow, error) {
		var row db.WorkspaceSnapshotRow
		err := r.Scan(&row.MachineID, &row.Data, &row.UpdatedAt)
		return row, err
	})
}

// SaveWorkspaceSnapshot upserts the cached workspace discovery snapshot for machineID.
func (s *Store) SaveWorkspaceSnapshot(ctx context.Context, machineID string, data json.RawMessage) error {
	exec, err := s.executor()
	if err != nil {
		return err
	}
	if strings.TrimSpace(machineID) == "" || strings.TrimSpace(machineID) != machineID || len(machineID) > workspaceboard.MaxIDBytes || !utf8.ValidString(machineID) || strings.ContainsFunc(machineID, unicode.IsControl) || len(data) > 4<<20 || !json.Valid(data) {
		return fmt.Errorf("%w: invalid workspace snapshot", workspaceboard.ErrInvalid)
	}
	_, err = exec.Exec(ctx, `INSERT INTO workspace_snapshots (machine_id, data) VALUES ($1, $2)
  ON CONFLICT (machine_id) DO UPDATE SET data = EXCLUDED.data, updated_at = now()`, machineID, []byte(data))
	return err
}
