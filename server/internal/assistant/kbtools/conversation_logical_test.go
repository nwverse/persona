package kbtools

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantshare"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type memoryPageHost struct {
	logicalhistory.Host
}

type memoryPageStore struct {
	ports.LogicalConversationStore
	row *db.LogicalConversation
}

func (s memoryPageStore) LogicalConversation(context.Context, string, string) (*db.LogicalConversation, error) {
	return s.row, nil
}

func TestConversationLogicalHistoryResumesAfterCompaction(t *testing.T) {
	end := 6
	first := logwire.Segment{ID: "one", Ordinal: 1, MachineID: "server", SessionID: "side-chat", State: "retired"}
	first.FrozenEnd, first.SourceHistory = &end, "h1"
	second := logwire.Segment{ID: "two", Ordinal: 2, MachineID: "server", SessionID: "main-chat", State: "active"}
	second.Offset, second.SourceHistory = end, "h2"
	lc := db.LogicalConversation{MachineID: "server", SessionID: "main-chat", Epoch: 2, History: "combined", Segments: []logwire.Segment{first, second}}
	st := memoryPageStore{row: &lc}
	history := logicalhistory.New(memoryPageHost{}, nil)
	_, digest, _ := assistantshare.PrepareOwnerTypedReceipt("Question")
	r := conversationhistory.NewOwnerReceipts([]db.AssistantShareReceipt{{ClientMsgID: "h1", ContentDigest: digest}, {ClientMsgID: "h2", ContentDigest: digest}})
	var w kbwire.ConversationWindow
	var got []int
	for _, after := range []int{0, 6, 6} {
		page, err := history.Page(t.Context(), st, &lc, durablehistory.Params{After: &after, Limit: 3})
		if err != nil {
			t.Fatal(err)
		}
		if err := appendConversationPage(&w, page, time.Time{}, r); err != nil {
			t.Fatal(err, page)
		}
		for _, l := range w.Lines {
			got = append(got, l.Cursor.After)
		}
		w = kbwire.ConversationWindow{End: w.End}
	}
	if !slices.Equal(got, []int{1, 6, 7, 9}) {
		t.Fatal(got)
	}
}

func (memoryPageHost) HistoryAnswer(_ context.Context, _, _ string, raw json.RawMessage) (json.RawMessage, bool, error) {
	var p durablehistory.Params
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, true, err
	}
	history, last, base := "h1", 6, 0
	if p.SessionID == "main-chat" {
		history, last, base = "h2", 3, 6
	}
	items := []proto.Item{
		{ID: "u", ClientMsgID: history, Seq: 1, TS: time.Unix(int64(base+1), 0), Role: "user", Kind: proto.KindText, Text: "Question"},
		{ID: "c", Seq: 2, TS: time.Unix(int64(base+2), 0), Role: "assistant", Kind: proto.KindText, Compact: &proto.Compact{}, Text: "Summary"},
		{ID: "a", Seq: last, TS: time.Unix(int64(base+last), 0), Role: "assistant", Kind: proto.KindText, Text: "Answer"},
	}
	data, err := json.Marshal(map[string]any{"history": history, "from_seq": 0, "to_seq": last, "items": items})
	return data, true, err
}
