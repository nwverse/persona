package conversationhistory_test

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistantshare"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Receipts for ordinary app sends are written under the logical conversation
// ids; a turn runs on a physical segment. The LoadOwnerReceipts fan-out must
// cover the segment, the logical root, every segment and known machine aliases,
// and preserve the original owner text for the restart notice.
func TestLoadOwnerReceiptsCoversLogicalRootAndAliases(t *testing.T) {
	store := &fakeOwnerReceiptStore{rows: map[[2]string][]db.AssistantShareReceipt{
		{"mac", "seg-1"}: {makeOwnerReceipt(t, "mac", "seg-1", "segment-msg", "segment words")},
		{"mac", "logical-1"}: {
			makeOwnerReceipt(t, "mac", "logical-1", "logical-msg", "logical words"),
			makeOwnerReceipt(t, "mac", "logical-1", "", "first words"),
		},
		{"alias", "seg-1"}: {makeOwnerReceipt(t, "alias", "seg-1", "alias-msg", "alias words")},
	}}
	root := &db.LogicalConversation{
		MachineID: "mac", SessionID: "logical-1",
		Segments: []logwire.Segment{{MachineID: "mac", SessionID: "seg-1"}},
	}
	opts := conversationhistory.NewOptions(true, []string{"mac", "alias"}, func(m string) string { return m }, nil, time.Now).
		Logical(func(machine, session string) (*db.LogicalConversation, error) {
			if machine == "mac" && session == "seg-1" {
				return root, nil
			}
			return nil, nil
		}, func(a, b string) bool { return a == "alias" && b == "mac" })

	receipts := opts.LoadOwnerReceipts(context.Background(), store, "mac", "seg-1")
	for id, want := range map[string]string{
		"segment-msg": "segment words",
		"logical-msg": "logical words",
		"alias-msg":   "alias words",
	} {
		if got := receipts.OwnerText(id, false); got != want {
			t.Errorf("OwnerText(%q) = %q, want %q", id, got, want)
		}
	}
	if got := receipts.OwnerText("later-id", true); got != "first words" {
		t.Errorf("reserved first-turn text from the logical root = %q, want %q", got, "first words")
	}

	// The digest lookup built from the same rows resolves the logical id and the reserved first-turn key.
	if !receipts.Matches(proto.Item{Role: "user", Kind: proto.KindText, ClientMsgID: "logical-msg", Text: "logical words"}, false) {
		t.Fatal("logical-root receipt missing from the digest lookup")
	}
	if !receipts.Matches(proto.Item{Role: "user", Kind: proto.KindText, Text: "first words"}, true) {
		t.Fatal("reserved first-turn key from the logical root should stay usable")
	}
	if receipts.Matches(proto.Item{Role: "user", Kind: proto.KindText, Text: "first words"}, false) {
		t.Fatal("first-turn key must not match a later item without allowFirstTurn")
	}
}

// The first owner turn is written under the reserved first-turn key even when
// the turn itself carries a channel message id.
func TestOwnerReceiptsOwnerText(t *testing.T) {
	receipts := conversationhistory.NewOwnerReceipts([]db.AssistantShareReceipt{
		{ClientMsgID: "channel-msg-1", OwnerTypedText: "channel words"},
		{ClientMsgID: assistantshare.FirstTurnReceiptKey, OwnerTypedText: "first-turn words"},
		{ClientMsgID: "other", OwnerTypedText: "other words"},
	})
	if got := receipts.OwnerText("channel-msg-1", false); got != "channel words" {
		t.Fatalf("exact key = %q", got)
	}
	// A channel first turn carries its channel message id while its receipt was
	// recorded under the reserved first-turn key.
	if got := receipts.OwnerText("channel-msg-1", true); got != "channel words" && got != "first-turn words" {
		t.Fatalf("first-turn lookup = %q", got)
	}
	// When the exact id is absent the reserved key still supplies first-turn text.
	if got := receipts.OwnerText("channel-msg-2", true); got != "first-turn words" {
		t.Fatalf("reserved key fallback = %q", got)
	}
	if got := receipts.OwnerText("channel-msg-2", false); got != "" {
		t.Fatalf("non-first turn must not read the reserved key: %q", got)
	}
}
