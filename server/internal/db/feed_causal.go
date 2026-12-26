package db

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// feedColumns is the canonical assistant_feed SELECT list shared by feed reads.
const feedColumns = `id, conversation, at, kind, ref, body, turn_id, after_item_id, causal_seq, causal_epoch`

// feedColumnsAliased prefixes feedColumns with a table alias.
func feedColumnsAliased(alias string) string {
	return alias + `.id, ` + alias + `.conversation, ` + alias + `.at, ` + alias + `.kind, ` +
		alias + `.ref, ` + alias + `.body, ` + alias + `.turn_id, ` + alias + `.after_item_id, ` +
		alias + `.causal_seq, ` + alias + `.causal_epoch`
}

type feedCausalQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// normalizeFeedAnchorID trims and bounds a causal anchor identifier to 512 UTF-8 bytes on a
// rune boundary, removing invalid UTF-8. Direct writes and the insert path both call it.
func normalizeFeedAnchorID(s string) string {
	s = strings.TrimSpace(strings.ToValidUTF8(s, ""))
	if len(s) <= 512 {
		return s
	}
	n := 0
	for n < len(s) {
		_, size := utf8.DecodeRuneInString(s[n:])
		if n+size > 512 {
			break
		}
		n += size
	}
	return s[:n]
}

// normalizeFeedCausalFields normalizes one row's causal fields before storage. Negative
// sequence or epoch values mean absent, never a fabricated anchor.
func normalizeFeedCausalFields(f *FeedRow) {
	f.TurnID = normalizeFeedAnchorID(f.TurnID)
	f.AfterItemID = normalizeFeedAnchorID(f.AfterItemID)
	if f.CausalSeq < 0 {
		f.CausalSeq = 0
	}
	if f.CausalEpoch < 0 {
		f.CausalEpoch = 0
	}
}

// NextFeedCausal allocates the next causal sequence and returns the current causal epoch for
// conversation. Allocation is a single atomic upsert, so concurrent writers receive strictly
// increasing sequences. The manager calls this before broadcasting a live item so the WS frame,
// the stored row and later HTTP pages carry the same anchor.
func (d *DB) NextFeedCausal(ctx context.Context, conversation string) (int64, int64, error) {
	return allocateFeedCausal(ctx, d.pool, conversation)
}

func allocateFeedCausal(ctx context.Context, q feedCausalQuerier, conversation string) (seq, epoch int64, err error) {
	err = q.QueryRow(ctx, `INSERT INTO assistant_feed_causal_state AS s (conversation, next_causal_seq, causal_epoch, updated_at)
		VALUES ($1, 2, 1, now())
		ON CONFLICT (conversation) DO UPDATE
		SET next_causal_seq = s.next_causal_seq + 1, updated_at = now()
		RETURNING next_causal_seq - 1, causal_epoch`, conversation).Scan(&seq, &epoch)
	return seq, epoch, err
}

// FeedClearFence returns the persisted clear fence for conversation: the causal epoch of
// the latest committed direction clear and the highest pre-clear feed causal sequence. A
// conversation with no clear has (0, 0, nil).
func (d *DB) FeedClearFence(ctx context.Context, conversation string) (clearEpoch, clearBeforeSeq int64, err error) {
	err = d.pool.QueryRow(ctx, `SELECT clear_epoch, clear_before_seq FROM assistant_feed_causal_state WHERE conversation = $1`, conversation).
		Scan(&clearEpoch, &clearBeforeSeq)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, nil
	}
	return clearEpoch, clearBeforeSeq, err
}

// FeedAll lists every feed row of conversation ordered by (at, id), without the 500-row
// pagination cap of Feed. Historical branch collection uses it to attribute anchors in
// conversations with long feed histories.
func (d *DB) FeedAll(ctx context.Context, conversation string) ([]FeedRow, error) {
	rows, err := d.pool.Query(ctx, `SELECT `+feedColumns+` FROM assistant_feed WHERE conversation = $1 ORDER BY at, id`, conversation)
	if err != nil {
		return nil, err
	}
	return scanFeed(rows)
}

// feedCausalForInsert resolves the causal fields for one insert. It normalizes the row's
// anchor identifiers and writes the allocated/effective sequence and epoch back into f so
// callers broadcasting or returning the row publish the same anchor stored by the read paths.
func feedCausalForInsert(ctx context.Context, tx pgx.Tx, f *FeedRow) (seq, epoch int64, err error) {
	normalizeFeedCausalFields(f)
	if f.CausalSeq <= 0 {
		seq, epoch, err = allocateFeedCausal(ctx, tx, f.Conversation)
		if err != nil {
			return 0, 0, err
		}
		if f.CausalEpoch > epoch {
			epoch = f.CausalEpoch
			if _, err := tx.Exec(ctx, `UPDATE assistant_feed_causal_state SET causal_epoch = GREATEST(causal_epoch, $2)
				WHERE conversation = $1`, f.Conversation, epoch); err != nil {
				return 0, 0, err
			}
		}
		f.CausalSeq, f.CausalEpoch = seq, epoch
		return seq, epoch, nil
	}
	seq = f.CausalSeq
	epoch = f.CausalEpoch
	if epoch <= 0 {
		epoch = 1
	}
	if _, err := tx.Exec(ctx, `INSERT INTO assistant_feed_causal_state AS s (conversation, next_causal_seq, causal_epoch, updated_at)
		VALUES ($1, $2, $3, now())
		ON CONFLICT (conversation) DO UPDATE SET
			next_causal_seq = GREATEST(s.next_causal_seq, EXCLUDED.next_causal_seq),
			causal_epoch = GREATEST(s.causal_epoch, EXCLUDED.causal_epoch),
			updated_at = now()`, f.Conversation, seq+1, epoch); err != nil {
		return 0, 0, err
	}
	f.CausalSeq, f.CausalEpoch = seq, epoch
	return seq, epoch, nil
}

// advanceFeedCausalRewriteTx marks an authoritative historical branch rewind in the same
// transaction as the rewrite. The epoch advances; the clear fence is untouched because a
// branch rewind retracts its own cards rather than clearing the conversation. The next
// sequence never moves below the current allocation watermark.
func advanceFeedCausalRewriteTx(ctx context.Context, tx pgx.Tx, conversation string, minNextSeq int64) error {
	if minNextSeq < 1 {
		minNextSeq = 1
	}
	_, err := tx.Exec(ctx, `INSERT INTO assistant_feed_causal_state AS s (conversation, next_causal_seq, causal_epoch, updated_at)
		VALUES ($1, $2, 2, now())
		ON CONFLICT (conversation) DO UPDATE SET
			next_causal_seq = GREATEST(s.next_causal_seq, EXCLUDED.next_causal_seq),
			causal_epoch = s.causal_epoch + 1,
			updated_at = now()`, conversation, minNextSeq)
	return err
}

// advanceFeedCausalClearTx commits the direction clear fence in the clear transaction. It
// atomically records the new causal epoch as clear_epoch and the highest pre-clear feed
// causal sequence (including the allocation watermark) as clear_before_seq, and keeps the
// next pre-clear-invisible write strictly above clear_before_seq. It never mixes the
// transcript clear_floor_seq coordinate into assistant_feed causal sequences.
func advanceFeedCausalClearTx(ctx context.Context, tx pgx.Tx, conversation string) error {
	var maxFeedSeq int64
	if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(causal_seq), 0) FROM assistant_feed WHERE conversation = $1`, conversation).Scan(&maxFeedSeq); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO assistant_feed_causal_state AS s
		(conversation, next_causal_seq, causal_epoch, clear_epoch, clear_before_seq, updated_at)
		VALUES ($1, GREATEST($2 + 1, 1), 2, 2, $2, now())
		ON CONFLICT (conversation) DO UPDATE SET
			next_causal_seq = GREATEST(s.next_causal_seq, GREATEST($2 + 1, 1)),
			causal_epoch = s.causal_epoch + 1,
			clear_epoch = s.causal_epoch + 1,
			clear_before_seq = GREATEST($2, s.next_causal_seq - 1),
			updated_at = now()`, conversation, maxFeedSeq)
	return err
}
