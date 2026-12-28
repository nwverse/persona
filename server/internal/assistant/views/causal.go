package views

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// FillStoredCausal fills zero causal fields of item from the persisted feed row with the same
// ID. CardShown and replay paths use it when a callback only knows the feed ID.
func FillStoredCausal(ctx context.Context, store any, item assistantwire.FeedItem) assistantwire.FeedItem {
	item = feedwindow.NormalizeFeedItem(item)
	if item.ID == "" || item.CausalSeq != 0 || item.CausalEpoch != 0 {
		return item
	}
	if st, ok := store.(interface {
		FeedItem(context.Context, string) (*db.FeedRow, error)
	}); ok {
		if row, err := st.FeedItem(ctx, item.ID); err == nil && row != nil {
			stored := feedwindow.FeedItemOfRow(*row)
			item.TurnID, item.AfterItemID = stored.TurnID, stored.AfterItemID
			item.CausalSeq, item.CausalEpoch = stored.CausalSeq, stored.CausalEpoch
		}
	}
	return feedwindow.NormalizeFeedItem(item)
}
