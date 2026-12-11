package searchindex

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/spaceborrow"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// borrowStore keeps the rows the index writes.
type borrowStore struct {
	searchStore
	rows  []db.SearchItemRow
	after int
}

func (s *borrowStore) PutSearchItems(_ context.Context, _, _, _ string, afterSeq int, items []db.SearchItemRow, _ bool) error {
	s.rows, s.after = append(s.rows, items...), afterSeq
	return nil
}

// ownerLinesHost records the items the owner's lines are taken from.
type ownerLinesHost struct {
	*fakeHost
	items []proto.Item
}

func (h *ownerLinesHost) OwnerLines(_ context.Context, _ proto.Session, _ []db.SearchItemRow, items []proto.Item) {
	h.items = append(h.items, items...)
}

// A turn that holds a private space's one-time borrow never enters chat search: neither the owner's question nor the
// reply, whose words come from the space (#29609). The cursor still moves past it, so it is not read again.
func TestSearchSkipsABorrowTurn(t *testing.T) {
	const word = "hypertension-reading-162"
	h := &ownerLinesHost{fakeHost: &fakeHost{FakeBase: platformtest.NewBase(t)}}
	c := New(h)
	c.search.init()
	c.search.fetch = func(context.Context, string, string, int) (searchPage, error) {
		return searchPage{History: "h", Items: []proto.Item{
			{Seq: 1, Role: "user", Kind: proto.KindText, Text: "plan my week"},
			{Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Here is a plan."},
			{Seq: 3, Role: "user", Kind: proto.KindText, Text: "what did my health notes say about " + word},
			{Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "conversation_read"},
			{Seq: 5, Role: "user", Kind: proto.KindToolResult, ToolUseID: "t1", Text: spaceborrow.Envelope("b1", "health", 2, word)},
			{Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "They mention " + word},
			{Seq: 7, Role: "user", Kind: proto.KindText, Text: "book a table"},
			{Seq: 8, Role: "assistant", Kind: proto.KindText, Text: "Booked."},
		}}, nil
	}
	st := &borrowStore{}
	cur, done, err := c.searchRead(context.Background(), st, proto.Session{MachineID: "server", SessionID: "main-search-borrow"}, searchCursor{}, false)
	if err != nil || !done {
		t.Fatalf("read: done=%v err=%v", done, err)
	}
	var seqs []int
	for _, r := range st.rows {
		if strings.Contains(r.Body, word) || strings.Contains(r.Body, "health notes") {
			t.Fatalf("a borrow turn row was indexed: %+v", r)
		}
		seqs = append(seqs, r.Seq)
	}
	if len(seqs) != 4 || seqs[0] != 1 || seqs[3] != 8 {
		t.Fatalf("indexed seqs %v, want the turns before and after the borrow", seqs)
	}
	if cur.afterSeq != 8 || st.after != 8 {
		t.Fatalf("cursor %d (stored %d), want 8: past the skipped turn", cur.afterSeq, st.after)
	}
	for _, it := range h.items {
		if strings.Contains(it.Text, word) {
			t.Fatalf("the owner's lines were given a borrow turn item: %+v", it)
		}
	}
}
