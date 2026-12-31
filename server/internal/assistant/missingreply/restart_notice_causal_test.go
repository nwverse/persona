package missingreply

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

type causalNoticeStore struct {
	row        db.FeedRow
	allocCalls int
	seq, epoch int64
}

func (s *causalNoticeStore) TurnExecutionForReply(context.Context, string, string, string) (*db.TurnExecution, error) {
	return nil, nil
}

func (s *causalNoticeStore) FinishTurnWithNotice(_ context.Context, _ db.TurnExecution, _ string, row db.FeedRow) (bool, bool, error) {
	s.row = row
	return true, true, nil
}

func (s *causalNoticeStore) NextFeedCausal(context.Context, string) (int64, int64, error) {
	s.allocCalls++
	return s.seq, s.epoch, nil
}

func TestRestartNoticePublishesCausalAnchor(t *testing.T) {
	store := &causalNoticeStore{seq: 7, epoch: 2}
	var published assistantwire.FeedItem
	publish := func(_ context.Context, conversation string, item assistantwire.FeedItem) {
		if conversation != "chat" {
			t.Fatalf("published conversation %q, want chat", conversation)
		}
		published = item
	}
	turn := db.TurnExecution{Machine: "box", Session: "chat", SegmentMachine: "box", SegmentSession: "chat", ClientMsgID: "msg-1"}
	settled, inserted, err := finishTurnNotice(t.Context(), store, publish, turn, "interrupted", "notice-1", "u1#0",
		assistantwire.FeedNoticeBody{Text: "restart", Cause: assistantwire.NoticeCauseRestart})
	if err != nil || !settled || !inserted {
		t.Fatalf("finishTurnNotice settled=%v inserted=%v err=%v", settled, inserted, err)
	}
	if store.allocCalls != 1 {
		t.Fatalf("allocator calls = %d, want 1", store.allocCalls)
	}
	wantTimeOK := !store.row.At.IsZero() && time.Since(store.row.At) < time.Minute
	if !wantTimeOK || store.row.TurnID != "u1#0" || store.row.AfterItemID != "u1#0" || store.row.CausalSeq != 7 || store.row.CausalEpoch != 2 {
		t.Fatalf("stored row causal = %+v", store.row)
	}
	if published.ID != "notice-1" || published.Conversation != "chat" || published.Kind != assistantwire.FeedNotice ||
		string(published.TurnID) != "u1#0" || string(published.AfterItemID) != "u1#0" ||
		published.CausalSeq != 7 || published.CausalEpoch != 2 {
		t.Fatalf("published item causal = %+v", published)
	}
}

func TestRestartNoticeNormalizesMultibyteAnchor(t *testing.T) {
	store := &causalNoticeStore{seq: 3, epoch: 1}
	var published assistantwire.FeedItem
	publish := func(_ context.Context, _ string, item assistantwire.FeedItem) { published = item }
	long := strings.Repeat("\u4e2d", 200)
	turn := db.TurnExecution{Machine: "box", Session: "chat", SegmentMachine: "box", SegmentSession: "chat", ClientMsgID: "msg-long"}
	settled, inserted, err := finishTurnNotice(t.Context(), store, publish, turn, "interrupted", "notice-long", long+"\xff",
		assistantwire.FeedNoticeBody{Text: "restart", Cause: assistantwire.NoticeCauseRestart})
	if err != nil || !settled || !inserted {
		t.Fatalf("finishTurnNotice settled=%v inserted=%v err=%v", settled, inserted, err)
	}
	want := strings.Repeat("\u4e2d", 170)
	if store.row.TurnID != want || store.row.AfterItemID != want || string(published.TurnID) != want || string(published.AfterItemID) != want {
		t.Fatalf("normalized anchors stored=%q/%q published=%q/%q", store.row.TurnID, store.row.AfterItemID, published.TurnID, published.AfterItemID)
	}
	if !utf8.ValidString(store.row.TurnID) || len(store.row.TurnID) != 510 {
		t.Fatalf("anchor len=%d valid=%v", len(store.row.TurnID), utf8.ValidString(store.row.TurnID))
	}
}
