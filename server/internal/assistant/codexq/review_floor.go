package codexq

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// ErrReviewFloorNotRecorded reports that no matching pending interaction occurrence was updated
// when persisting requires_review=true.
var ErrReviewFloorNotRecorded = errors.New("interaction review floor was not recorded")

// ReviewFloorUpdater persists a monotonic requires_review=true transition on a pending interaction occurrence. It
// also reads and inserts rows, since the card's first save may have failed and left nothing to update.
type ReviewFloorUpdater interface {
	RecordStore
	InsertInteraction(context.Context, proto.Interaction) error
	SetInteractionRequiresReview(context.Context, proto.Interaction) error
}

// CarriesReviewFloor reports whether ix is a card a review floor applies to: a permission card with outward,
// command-gate or message-preview metadata. An ordinary permission card never has one.
func CarriesReviewFloor(ix proto.Interaction) bool {
	return ix.Kind == proto.IxPermission && (ix.OutwardWrite || ix.GatedCommand != nil || ix.MessagePreview != nil)
}

func interactionOccurrenceTimeSQL(value string) string {
	return `(EXTRACT(EPOCH FROM DATE_TRUNC('second', (` + value + `)::timestamptz)), COALESCE(RPAD(SUBSTRING(` + value + ` FROM '\.([0-9]+)'), 9, '0'), '000000000'))`
}

var updateRequiresReviewSQL = `UPDATE interactions SET payload = payload || $5::jsonb
	WHERE id = $1 AND machine_id = $2 AND session_id = $3 AND status = 'pending' AND ` +
	interactionOccurrenceTimeSQL("payload->>'created_at'") + ` = ` + interactionOccurrenceTimeSQL("$4::text")

// SetInteractionRequiresReviewWithExecutor monotonically persists requires_review=true on the
// exact pending interaction occurrence over a domain-neutral db.Executor via db.FencedWriteTx,
// preserving writer-fence stats and observe/enforce behavior on leased *db.DB handles.
func SetInteractionRequiresReviewWithExecutor(ctx context.Context, exec db.Executor, ix proto.Interaction) error {
	if exec == nil {
		return db.ErrNilExecutor
	}
	patch, err := json.Marshal(map[string]any{"requires_review": true})
	if err != nil {
		return err
	}
	var affected int64
	err = db.FencedWriteTx(ctx, exec, "interactions", func(txCtx context.Context, tx pgx.Tx) error {
		tag, execErr := tx.Exec(txCtx, updateRequiresReviewSQL, ix.ID, ix.MachineID, ix.SessionID, ix.CreatedAt.Format(time.RFC3339Nano), patch)
		if execErr != nil {
			return execErr
		}
		affected = tag.RowsAffected()
		return nil
	})
	if err != nil {
		return err
	}
	if affected != 1 {
		return ErrReviewFloorNotRecorded
	}
	return nil
}

// PersistRequiresReview monotonically persists requires_review=true through updater; a nil
// updater (stores without durable history or updater support) is a no-op.
func PersistRequiresReview(ctx context.Context, timeout time.Duration, updater ReviewFloorUpdater, ix proto.Interaction) error {
	if !ix.RequiresReview || updater == nil {
		return nil
	}
	writeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return RecordRequiresReview(writeCtx, updater, ix)
}

// RecordRequiresReview sets requires_review=true on ix's pending row. When this occurrence has no row at all, because
// its first save failed, or one that startup cancelled and InsertInteraction reopens, it saves ix first. Any other row of
// this occurrence that already ended is left alone and answers ErrReviewFloorNotRecorded.
func RecordRequiresReview(ctx context.Context, updater ReviewFloorUpdater, ix proto.Interaction) error {
	err := updater.SetInteractionRequiresReview(ctx, ix)
	if !errors.Is(err, ErrReviewFloorNotRecorded) {
		return err
	}
	rec, readErr := updater.InteractionRecord(ctx, ix.ID)
	if readErr != nil {
		return readErr
	}
	if rec != nil && rec.Interaction.MachineID == ix.MachineID && rec.Interaction.SessionID == ix.SessionID &&
		rec.Interaction.CreatedAt.Equal(ix.CreatedAt) && !cancelledAtStartup(rec, ix) {
		return err
	}
	if insertErr := updater.InsertInteraction(ctx, ix); insertErr != nil {
		return insertErr
	}
	return updater.SetInteractionRequiresReview(ctx, ix)
}

// cancelledAtStartup reports whether rec, a row of ix's occurrence, is one db.InsertInteraction reopens for ix.
func cancelledAtStartup(rec *db.InteractionRecord, ix proto.Interaction) bool {
	return rec.Status == "cancelled" && rec.Resolution == nil && !ix.Resumable
}

// PersistHandoffReview monotonically persists requires_review=true when handoff tightened prev to next.
func PersistHandoffReview(ctx context.Context, timeout time.Duration, updater ReviewFloorUpdater, prev, next proto.Interaction) error {
	if !next.RequiresReview || prev.RequiresReview {
		return nil
	}
	return PersistRequiresReview(ctx, timeout, updater, next)
}

// ApplyGatedOutwardReviewFloor enforces ApplyOutwardReviewFloor on cards carrying command-gate
// or message-preview metadata.
func ApplyGatedOutwardReviewFloor(ix *proto.Interaction, inlinePreviewEnabled bool) {
	if ix.GatedCommand != nil || ix.MessagePreview != nil {
		ApplyOutwardReviewFloor(ix, inlinePreviewEnabled)
	}
}

// ApplyOutwardReviewFloor enforces the monotonic manager-side review floor across
// interaction.create, codex listing sync, and card registration.
func ApplyOutwardReviewFloor(ix *proto.Interaction, inlinePreviewEnabled bool) {
	if ix.Kind != proto.IxPermission {
		return
	}
	ix.EnforceMessagePreviewReviewFloor()
	if !inlinePreviewEnabled && ix.IsOutwardCard() {
		ix.RequiresReview = true
	}
}

// PreserveRecordedReviewFloor merges any existing same-occurrence live or durable pending
// RequiresReview=true onto ix before autonomous or remembered-route checks. Only a live
// RequiresReview=true short-circuits the durable read; durable read errors propagate fail-closed.
// A card no review floor applies to reads nothing, so a store that fails does not fail it.
func PreserveRecordedReviewFloor(
	ctx context.Context,
	ix *proto.Interaction,
	pending func(string) (proto.Interaction, bool),
	sameOccurrence func(a, b proto.Interaction) bool,
	recorded func(context.Context, proto.Interaction) (*db.InteractionRecord, error),
) error {
	if !CarriesReviewFloor(*ix) || ix.RequiresReview || ix.ID == "" {
		return nil
	}
	if cur, ok := pending(ix.ID); ok && sameOccurrence(*ix, cur) && cur.RequiresReview {
		ix.RequiresReview = true
		return nil
	}
	rec, err := recorded(ctx, *ix)
	if err != nil {
		return err
	}
	if rec != nil && rec.Status == "pending" && rec.Interaction.RequiresReview {
		ix.RequiresReview = true
	}
	return nil
}

// ApplyListedUpdates runs the post-SyncListed settlement, review-floor, display, and removal
// steps in order outside the cardbook lock.
func ApplyListedUpdates[T comparable](
	settled map[T]Outcome,
	endDeparted func(),
	rechecks []chan<- struct{},
	changed, screens, gone []T,
	interaction func(T) proto.Interaction,
	settle func(T, Outcome),
	settleReviews func(),
	show func(T),
	endScreen func(proto.Interaction),
	endGone func(proto.Interaction) error,
	finished func(T),
	logf func(string, ...any),
) {
	for card, out := range settled {
		settle(card, out)
	}
	endDeparted()
	Recheck(rechecks...)
	settleReviews()
	for _, card := range changed {
		show(card)
	}
	for _, card := range screens {
		endScreen(interaction(card))
		finished(card)
	}
	for _, card := range gone {
		if err := endGone(interaction(card)); err != nil {
			logf("record Codex occurrence outcome: %v", err)
		}
		finished(card)
	}
}

// FinishJoinedReview serializes per-ID admission across durable review-floor confirmation for a
// joined card, preserving orphan grace timers on write failure and handling in-flight answer,
// EndSession, grace expiry, and removal races without re-broadcasting.
func FinishJoinedReview(
	ctx context.Context,
	shown proto.Interaction,
	changed, reviewRaised, restarts bool,
	updater ReviewFloorUpdater,
	persistTimeout time.Duration,
	errNotPending error,
	dismissedReason func(status string) string,
	settled func() (answered, ending, expired bool),
	confirm func() (confirmedShown proto.Interaction, shouldShow, pending, ending, expired, confirmedRestart bool),
	release func(),
	show func(proto.Interaction),
	await func() (proto.Resolution, error),
) (outRestarts, done bool, res proto.Resolution, err error) {
	if !changed {
		release()
		return restarts, false, proto.Resolution{}, nil
	}
	showCard := true
	if reviewRaised {
		if persistErr := PersistRequiresReview(ctx, persistTimeout, updater, shown); persistErr != nil {
			if answered, ending, expired := settled(); answered {
				release()
				r, aerr := await()
				return false, true, r, aerr
			} else if ending {
				release()
				return false, true, DismissedResolution(expired, dismissedReason), nil
			}
			return false, true, proto.Resolution{}, persistErr
		}
		confirmedShown, shouldShow, pending, ending, expired, confirmedRestart := confirm()
		if !pending {
			release()
			if ending {
				return false, true, DismissedResolution(expired, dismissedReason), nil
			}
			return false, true, proto.Resolution{}, errNotPending
		}
		shown, showCard = confirmedShown, shouldShow
		restarts = restarts || confirmedRestart
	}
	release()
	if showCard {
		show(shown)
	}
	return restarts, false, proto.Resolution{}, nil
}

// DismissedResolution builds the cancelled or expired Dismiss resolution for a card whose wait ended.
func DismissedResolution(expired bool, dismissedReason func(string) string) proto.Resolution {
	status := "cancelled"
	if expired {
		status = "expired"
	}
	return proto.Resolution{Dismiss: true, Reason: dismissedReason(status)}
}
