package views

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

type storedCausalFeed struct{ row *db.FeedRow }

func (s storedCausalFeed) FeedItem(context.Context, string) (*db.FeedRow, error) {
	return s.row, nil
}

func TestFillStoredCausalReadsPersistedAnchor(t *testing.T) {
	store := storedCausalFeed{row: &db.FeedRow{ID: "feed-1", Conversation: "c1", At: time.Unix(0, 1),
		Kind: "view", TurnID: "u1", AfterItemID: "u1", CausalSeq: 5, CausalEpoch: 2}}
	got := FillStoredCausal(t.Context(), store, assistantwire.FeedItem{ID: "feed-1", Conversation: "c1", Kind: "view"})
	if string(got.TurnID) != "u1" || string(got.AfterItemID) != "u1" || got.CausalSeq != 5 || got.CausalEpoch != 2 {
		t.Fatalf("FillStoredCausal = %+v", got)
	}
	existing := assistantwire.FeedItem{ID: "feed-1", CausalSeq: 7, CausalEpoch: 3}
	if got := FillStoredCausal(t.Context(), store, existing); got.CausalSeq != 7 || got.CausalEpoch != 3 {
		t.Fatalf("FillStoredCausal overwrote existing anchor: %+v", got)
	}
}
