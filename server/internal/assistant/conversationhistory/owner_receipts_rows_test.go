package conversationhistory_test

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Receipts for ordinary app sends are written under the logical conversation
// ids; a turn runs on a physical segment. The row fan-out must cover the
// segment, the logical root, every segment and known machine aliases.
func TestLoadOwnerReceiptRowsCoversLogicalRootAndAliases(t *testing.T) {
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

	rows := opts.LoadOwnerReceiptRows(context.Background(), store, "mac", "seg-1")
	got := map[string]string{}
	for _, r := range rows {
		got[r.ClientMsgID] = r.OwnerTypedText
	}
	for id, want := range map[string]string{
		"segment-msg": "segment words",
		"logical-msg": "logical words",
		"alias-msg":   "alias words",
	} {
		if got[id] != want {
			t.Errorf("receipt %q = %q, want %q (rows=%v)", id, got[id], want, rows)
		}
	}
	if len(rows) != 4 {
		t.Fatalf("duplicate fan-out rows: %d (%v)", len(rows), rows)
	}

	// The digest lookup built from the same rows resolves the logical id and the reserved first-turn key.
	receipts := opts.LoadOwnerReceipts(context.Background(), store, "mac", "seg-1")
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
