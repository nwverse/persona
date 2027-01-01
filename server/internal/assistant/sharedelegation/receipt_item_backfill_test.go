package sharedelegation

import (
	"context"
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantshare"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

func TestBackfillReceiptItemIDWriteOnce(t *testing.T) {
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := context.Background()
	store, err := db.Open(ctx, dsn, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	const machine = "box-receipt-item"
	const session = "asst-receipt-item-conv"
	const clientMsgID = "cmsg-item-1"
	const text = "Owner words that need a transcript line."

	if ok := RecordAssistantOwnerText(ctx, store, machine, session, clientMsgID, text); !ok {
		t.Fatal("record receipt failed")
	}
	// First-turn key must never be backfilled from a transcript echo.
	if ok := RecordAssistantOwnerText(ctx, store, machine, session, "", "First turn words."); !ok {
		t.Fatal("record first-turn receipt failed")
	}

	q := db.NewExecutor(store)
	updated, err := BackfillReceiptItemID(ctx, q, machine, session, clientMsgID, "line-abc#0")
	if err != nil || updated != 1 {
		t.Fatalf("first backfill = (%d, %v), want (1, nil)", updated, err)
	}
	// A second echo with another line id must not overwrite the write-once value.
	updated, err = BackfillReceiptItemID(ctx, q, machine, session, clientMsgID, "line-other#0")
	if err != nil || updated != 0 {
		t.Fatalf("second backfill = (%d, %v), want (0, nil)", updated, err)
	}

	rows, err := store.AssistantShareReceipts(ctx, machine, session)
	if err != nil {
		t.Fatal(err)
	}
	var gotItemID string
	for _, r := range rows {
		if r.ClientMsgID == clientMsgID {
			gotItemID = r.ItemID
		}
	}
	if gotItemID != "line-abc#0" {
		t.Fatalf("item_id = %q, want line-abc#0 (not overwritten)", gotItemID)
	}

	// Unknown row and reserved/empty arguments update nothing and do not error.
	for _, tc := range []struct {
		name      string
		machine   string
		session   string
		clientMsg string
		itemID    string
	}{
		{"unknown row", machine, session, "no-such-id", "line-x"},
		{"empty machine", "", session, clientMsgID, "line-x"},
		{"empty session", machine, "", clientMsgID, "line-x"},
		{"empty client id", machine, session, "", "line-x"},
		{"first-turn key", machine, session, assistantshare.FirstTurnReceiptKey, "line-x"},
		{"empty line", machine, session, clientMsgID, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, err := BackfillReceiptItemID(ctx, q, tc.machine, tc.session, tc.clientMsg, tc.itemID)
			if err != nil || n != 0 {
				t.Fatalf("BackfillReceiptItemID = (%d, %v), want (0, nil)", n, err)
			}
		})
	}
}
