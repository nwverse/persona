package db

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/kbwire"
)

func (d *DB) KBRetainCheckpoint(ctx context.Context, stream kbwire.EventStreamID, consumer kbwire.EventConsumer) (kbwire.RetainCheckpoint, error) {
	var state kbwire.RetainCheckpoint
	var raw []byte
	err := d.pool.QueryRow(ctx, `SELECT position, retain_version, retain_progress FROM kb_event_checkpoints
		WHERE stream_id=$1 AND consumer=$2`, stream, consumer).Scan(&state.Position, &state.Version, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return state, nil
	}
	if err == nil && len(raw) != 0 {
		err = json.Unmarshal(raw, &state.Progress)
	}
	return state, err
}

// SaveKBRetainProgress fences the staged request against a newer delivery,
// acknowledgement or purge. A crash before the RPC leaves this same request
// ready for retry. The caller may dispatch only after this write succeeds.
func (d *DB) SaveKBRetainProgress(ctx context.Context, stream kbwire.EventStreamID, consumer kbwire.EventConsumer, state kbwire.RetainCheckpoint, progress kbwire.RetainProgress) error {
	if stream == "" || consumer == "" || state.Position < 0 || progress.EventID == "" || progress.NextRef < 0 ||
		(progress.Pending != nil && (progress.Pending.Bytes <= 0 || progress.Pending.Bytes > kbwire.RetainContentMost ||
			len(progress.Pending.LineDigests) > kbwire.RetainLineDigestMost || len(progress.Pending.Metadata) > kbwire.RetainContentMost)) {
		return errors.New("invalid retain checkpoint")
	}
	if pending := progress.Pending; pending != nil {
		var valid bool
		switch {
		case pending.Ref.Kind == kbwire.SourceSummary:
			valid = pending.Ref.Day == "" && pending.Metadata == "" && len(pending.LineDigests) == 0
		case pending.Ref.Day == "":
			valid = len(pending.LineDigests) == 0 && len(pending.Metadata) == pending.Bytes
		default:
			valid = pending.Metadata == ""
		}
		if !valid {
			return errors.New("invalid retain material reference")
		}
	}
	raw, err := json.Marshal(progress)
	if err != nil {
		return err
	}
	return d.fencedWriteTx(ctx, "kb_event_checkpoints", func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO kb_event_checkpoints (stream_id,consumer,position) VALUES ($1,$2,0)
			ON CONFLICT (stream_id,consumer) DO NOTHING`, stream, consumer); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE kb_event_checkpoints SET retain_progress=$5, retain_version=retain_version+1, updated_at=now()
			WHERE stream_id=$1 AND consumer=$2 AND position=$3 AND retain_version=$4
			AND EXISTS (SELECT 1 FROM kb_source_events WHERE stream_id=$1 AND position=$3+1 AND event_id=$6)`,
			stream, consumer, state.Position, state.Version, raw, progress.EventID)
		if err == nil && tag.RowsAffected() != 1 {
			return kbwire.ErrSourceEventGap
		}
		return err
	})
}

// DiscardKBPurgeRetainProgress removes staged material on source deletion,
// including from stopped consumers. Explicit connector ownership takes
// precedence over the legacy archive aliases, as it does in the KB.
func (d *DB) DiscardKBPurgeRetainProgress(ctx context.Context, source string, aliases []string) error {
	return d.fencedWriteTx(ctx, "kb_event_checkpoints", func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kb_event_checkpoints SET retain_progress=NULL, retain_version=retain_version+1, updated_at=now()
			WHERE retain_progress->'pending' IS NOT NULL AND (
			  retain_progress->'pending'->>'connector'=$1 OR
			  (COALESCE(retain_progress->'pending'->>'connector', '')='' AND
			   retain_progress->'pending'->>'archive_source'=ANY($2::text[]) AND
			   starts_with(retain_progress->'pending'->'ref'->>'chat_id', (retain_progress->'pending'->>'archive_source') || '-')))`,
			source, append([]string{source}, aliases...))
		return err
	})
}
