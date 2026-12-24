package missingreply

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type restartReplyHost interface {
	RestartOwnsReply(context.Context, string, string, string) bool
}

type restartReplyStore interface {
	TurnRestartOwnsReply(context.Context, string, string, string, time.Time) (bool, error)
}

type turnReplyNoticeStore interface {
	TurnExecutionForReply(context.Context, string, string, string) (*db.TurnExecution, error)
	FinishTurnWithNotice(context.Context, db.TurnExecution, string, db.FeedRow) (settled, inserted bool, err error)
}

// RestartOwnsReply keeps the ordinary retry and the restart scan from both
// handling a pre-boot input.
func (h funcHost) RestartOwnsReply(ctx context.Context, machine, session, input string) bool {
	store, ok := h.Store().(restartReplyStore)
	if !ok || h.e.started.IsZero() || input == "" {
		return false
	}
	owns, err := store.TurnRestartOwnsReply(ctx, machine, session, input, h.e.started)
	return err != nil || owns
}

// RestartNotice binds the existing conversation notice to the transaction
// that moves a recoverable owner input to manual recovery.
func RestartNotice(h platform.Base, publish func(context.Context, string, assistantwire.FeedItem)) func(context.Context, db.TurnExecution, string, string) (bool, error) {
	return func(ctx context.Context, turn db.TurnExecution, reason, itemID string) (bool, error) {
		store, ok := h.Store().(turnReplyNoticeStore)
		if !ok {
			return false, nil
		}
		id := replyNoticeID(turn.SegmentMachine, turn.SegmentSession, itemID)
		if itemID == "" {
			id = replyNoticeID(turn.Machine, turn.Session, "restart:"+turn.ClientMsgID)
		}
		return finishTurnNotice(ctx, store, publish, turn, reason, id, i18n.T(h.Lang(ctx), "injected.restart_interrupted"))
	}
}

func (h funcHost) finishMissingReply(ctx context.Context, machine, session string, owner proto.Item, id, text string) error {
	if store, ok := h.Store().(turnReplyNoticeStore); ok && owner.ClientMsgID != "" {
		turn, err := store.TurnExecutionForReply(ctx, machine, session, owner.ClientMsgID)
		if err != nil {
			return err
		}
		if turn != nil {
			if turn.State == db.TurnResuming || turn.CreatedAt.Before(h.e.started) {
				return nil // the ordinary retry does not own this turn
			}
			_, err := finishTurnNotice(ctx, store, h.e.publishNotice, *turn, "missing reply retry exhausted", id, text)
			return err
		}
	}
	_, err := h.AppendFeedOnce(ctx, id, session, assistantwire.FeedNotice, "", assistantwire.FeedNoticeBody{Text: text})
	return err
}

func finishTurnNotice(ctx context.Context, store turnReplyNoticeStore, publish func(context.Context, string, assistantwire.FeedItem), turn db.TurnExecution, reason, id, text string) (bool, error) {
	body, err := json.Marshal(assistantwire.FeedNoticeBody{Text: text})
	if err != nil {
		return false, err
	}
	at := time.Now().UTC()
	settled, inserted, err := store.FinishTurnWithNotice(ctx, turn, reason, db.FeedRow{
		ID: id, Conversation: turn.Session, At: at, Kind: assistantwire.FeedNotice, Body: body,
	})
	if inserted && publish != nil {
		publish(ctx, turn.Session, assistantwire.FeedItem{
			ID: id, Conversation: turn.Session, At: at, Kind: assistantwire.FeedNotice, Body: body,
		})
	}
	return settled, err
}

// ReplyAttempted reads the ordinary missing-reply claim before restart recovery
// spends its budget. The claim can have committed before its send was recorded.
func ReplyAttempted(h platform.Base) func(context.Context, db.TurnExecution) (bool, error) {
	return func(ctx context.Context, turn db.TurnExecution) (bool, error) {
		store, ok := h.Store().(replyInputStore)
		if !ok {
			return false, nil
		}
		var input replyInput
		_, err := store.Setting(ctx, replyInputPrefix+turn.Machine+"/"+turn.Session, &input)
		return input.ID == turn.ClientMsgID && input.Attempted, err
	}
}
