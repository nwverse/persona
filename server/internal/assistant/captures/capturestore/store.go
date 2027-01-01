// Package capturestore persists quick captures (assistant_captures) in
// PostgreSQL over the domain-neutral db.Executor seam.
//
//persona:layer application
package capturestore

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/captureswire"
	"github.com/nwverse/persona/server/internal/db"
)

// Quick capture (#13502, migrations/manager/20261123053622_assistant_captures.sql): the manager checks what a capture
// is and what its status may become; the store keeps what it is given, one capture per client id.

const captureColumns = `id, client_id, created_at, source, kind, text, url, space_hint, status, sort, filed_to, attempts, error, updated_at`

// Store owns PostgreSQL persistence for assistant_captures without expanding *db.DB.
// It implements the neutral captureswire.Store (Reader + Writer) contract directly.
type Store struct {
	exec db.Executor
}

var (
	_ captureswire.Store  = (*Store)(nil)
	_ captureswire.Reader = (*Store)(nil)
	_ captureswire.Writer = (*Store)(nil)
)

// New wraps database through db.NewExecutor so every statement uses the guarded
// pool, role bulkheads, and manager writer-lease fence.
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

func scanCapture(row pgx.Row) (captureswire.Capture, error) {
	var (
		id, clientID, source, kind, text, url, spaceHint, status, errText string
		createdAt, updatedAt                                              time.Time
		sortRaw, filedToRaw                                               []byte
		attempts                                                          int
	)
	err := row.Scan(&id, &clientID, &createdAt, &source, &kind, &text, &url, &spaceHint, &status, &sortRaw,
		&filedToRaw, &attempts, &errText, &updatedAt)
	if err != nil {
		return captureswire.Capture{}, err
	}
	return captureswire.Capture{
		ID:        captureswire.CaptureID(id),
		ClientID:  captureswire.ClientID(clientID),
		CreatedAt: createdAt,
		Source:    assistantwire.CaptureSource(source),
		Kind:      assistantwire.CaptureKind(kind),
		Text:      text,
		URL:       url,
		SpaceHint: captureswire.SpaceSlug(spaceHint),
		Status:    assistantwire.CaptureStatus(status),
		Sort:      sortRaw,
		FiledTo:   filedToRaw,
		Attempts:  attempts,
		Error:     captureswire.ErrorText(errText),
		UpdatedAt: updatedAt,
	}, nil
}

// InsertCapture keeps c as a new capture (status new) and answers it as kept, created true. A capture of the same
// client id kept before is answered instead, as it is now, created false: a device's retry is one capture.
func (s *Store) InsertCapture(ctx context.Context, c captureswire.Capture) (captureswire.Capture, bool, error) {
	exec, err := s.executor()
	if err != nil {
		return captureswire.Capture{}, false, err
	}
	got, err := scanCapture(exec.QueryRow(ctx, `INSERT INTO assistant_captures (id, client_id, source, kind, text, url, space_hint)
		VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT (client_id) DO NOTHING RETURNING `+captureColumns,
		string(c.ID), string(c.ClientID), string(c.Source), string(c.Kind), c.Text, c.URL, string(c.SpaceHint)))
	if err == nil {
		return got, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return captureswire.Capture{}, false, err
	}
	// Kept before (by this statement's start, or by a writer it waited for: a statement of its own sees that one).
	got, err = scanCapture(exec.QueryRow(ctx, `SELECT `+captureColumns+` FROM assistant_captures WHERE client_id = $1`, string(c.ClientID)))
	return got, false, err
}

// Captures are the captures f selects.
func (s *Store) Captures(ctx context.Context, f captureswire.Filter) ([]captureswire.Capture, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 200
	}
	statuses := statusStrings(f.Statuses)
	var beforeAt *time.Time
	if !f.Before.CreatedAt.IsZero() {
		t := f.Before.CreatedAt
		beforeAt = &t
	}
	rows, err := exec.Query(ctx, `SELECT `+captureColumns+` FROM assistant_captures
		WHERE (cardinality($1::text[]) = 0 OR status = ANY($1)) AND updated_at >= $2
		AND ($4::timestamptz IS NULL OR (created_at, id) < ($4, $5::text))
		ORDER BY created_at DESC, id DESC LIMIT $3`, statuses, f.UpdatedSince, limit, beforeAt, string(f.Before.ID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []captureswire.Capture
	for rows.Next() {
		c, err := scanCapture(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// CapturesToSort are the captures the manager's work loop takes up, at most limit: new ones, and sorted ones meant to
// be filed on their own (sort.auto_file) that were not yet, each tried fewer than maxAttempts times. New ones come
// first, then the oldest: captures waiting for a computer that can file them count no try, so they must never fill a
// batch ahead of a new one.
func (s *Store) CapturesToSort(ctx context.Context, maxAttempts, limit int) ([]captureswire.Capture, error) {
	exec, err := s.executor()
	if err != nil {
		return nil, err
	}
	rows, err := exec.Query(ctx, `SELECT `+captureColumns+` FROM assistant_captures
		WHERE attempts < $1 AND (status = 'new' OR (status = 'sorted' AND (sort->>'auto_file')::boolean IS TRUE))
		ORDER BY (status = 'new') DESC, created_at, id LIMIT $2`, maxAttempts, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []captureswire.Capture
	for rows.Next() {
		c, err := scanCapture(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// SetCaptureResult records what the work loop made of capture id: its status, sort and filed_to (nil keeps each as it
// is), the error of a try that failed ("" clears it), and one more try when tried. Only a capture still new or sorted
// changes, so the loop never overwrites what the user did meanwhile; changed says whether it did.
func (s *Store) SetCaptureResult(ctx context.Context, id captureswire.CaptureID, status assistantwire.CaptureStatus,
	sort, filedTo []byte, errText string, tried bool) (bool, error) {
	exec, err := s.executor()
	if err != nil {
		return false, err
	}
	tag, err := exec.Exec(ctx, `UPDATE assistant_captures SET status = $2, sort = coalesce($3::jsonb, sort),
		filed_to = coalesce($4::jsonb, filed_to), error = $5, attempts = attempts + CASE WHEN $6 THEN 1 ELSE 0 END, updated_at = now()
		WHERE id = $1 AND status IN ('new', 'sorted')`, string(id), string(status), nullJSON(sort), nullJSON(filedTo), errText, tried)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func statusStrings(statuses []assistantwire.CaptureStatus) []string {
	out := make([]string, len(statuses))
	for i, st := range statuses {
		out[i] = string(st)
	}
	return out
}

// nullJSON is b as a parameter: NULL for nil, so coalesce keeps the column.
func nullJSON(b []byte) any {
	if b == nil {
		return nil
	}
	return string(b)
}
