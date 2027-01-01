//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
)

// A new event that continues a done one hangs under it, set by continues (#2128).
func TestInboxParentFromContinues(t *testing.T) {
	g := &groupLark{batch: groupBatch(), placed: map[string]bool{}}
	_, client := newGroupModel(t, groupAnswerOK)
	h, _ := groupHub(t, g, client)
	h.collectInbox(context.Background(), roundPoll)
	h.waitGrouping()
	fresh := h.Service.inbox.look().Items()["lark:F1:1061"]
	if fresh == nil || fresh.Parent == nil || *fresh.Parent != (record.InboxParent{Kind: ledger.ParentInbox, ID: "lark:F1:900", By: ledger.ParentByContinues}) {
		t.Fatalf("new event's parent %+v", fresh)
	}
	if p := h.Service.inbox.look().Items()["lark:F1:1051"].Parent; p != nil {
		t.Fatalf("an event that continues nothing got parent %+v", p)
	}
	items, _ := inboxTriageOf(t, h)
	for _, x := range items {
		m := x.(map[string]any)
		if m["id"] == "lark:F1:1061" {
			p, _ := m["parent"].(map[string]any)
			if p["kind"] != "inbox" || p["id"] != "lark:F1:900" || p["by"] != "continues" {
				t.Fatalf("listed parent %v", m["parent"])
			}
		}
	}
}
