package feedwindow

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversationtopics/topicprogress"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// draftFeedStore suppresses a draft card whose progress generation was already dismissed.
type draftFeedStore interface {
	AppendDraftFeed(context.Context, db.FeedRow) (bool, error)
}

// AppendStored writes one resolved feed item through the assistant's durable store, keeping
// the existing once/draft/topic-progress semantics. proceed is false when the caller should
// stop without broadcasting (a duplicate once id, a suppressed draft, or a resolve race);
// fresh is the value the caller returns in that case.
func AppendStored(ctx context.Context, store platform.Store, item assistantwire.FeedItem, body any, once bool) (fresh, proceed bool, err error) {
	if once {
		if have, err := store.FeedItem(ctx, item.ID); err != nil {
			return false, false, err
		} else if have != nil {
			return false, false, nil
		}
	}
	item = NormalizeFeedItem(item)
	row := FeedRowOfItem(item)
	if ds, ok := store.(draftFeedStore); item.Kind == "message" && ok {
		inserted, err := ds.AppendDraftFeed(ctx, row)
		if err != nil || !inserted {
			return true, false, err
		}
		return true, true, nil
	}
	if err := topicprogress.AppendFeed(ctx, store, row, body); err != nil {
		if have, lookErr := store.FeedItem(ctx, item.ID); once && lookErr == nil && have != nil {
			return false, false, nil // written meanwhile by another look at the same turn
		}
		return false, false, err
	}
	return true, true, nil
}

// MarkSentItems records sent message cards through store and maps each changed row with its
// causal fields. When broadcast is non-nil every returned item is also delivered through it,
// so the response items and live broadcast frames carry the same stored anchor.
func MarkSentItems(ctx context.Context, store any, kind, ref string, at time.Time, patch json.RawMessage,
	tell bool, broadcast func(context.Context, string, assistantwire.FeedItem)) ([]assistantwire.FeedItem, error) {
	st, ok := store.(interface {
		MarkFeedSent(context.Context, string, string, time.Time, json.RawMessage) ([]db.FeedRow, error)
	})
	if !ok {
		return nil, nil
	}
	rows, err := st.MarkFeedSent(ctx, kind, ref, at, patch)
	if err != nil {
		return nil, err
	}
	out := make([]assistantwire.FeedItem, 0, len(rows))
	for _, row := range rows {
		item := FeedItemOfRow(row)
		out = append(out, item)
		if tell && broadcast != nil {
			broadcast(ctx, item.Conversation, item)
		}
	}
	return out, nil
}
