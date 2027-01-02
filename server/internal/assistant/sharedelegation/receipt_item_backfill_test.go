package sharedelegation

import (
	"context"
	"encoding/json"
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

func TestSegmentReceiptMirrorClaimsRootLockOnce(t *testing.T) {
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

	const rootM, rootS, physM, physS, cid = "box-seg-root", "root-conv", "box-seg-root", "phys-2", "cmsg-seg-1"
	if ok := RecordAssistantOwnerText(ctx, store, rootM, rootS, cid, "Segment owner text."); !ok {
		t.Fatal("record root receipt failed")
	}
	q := db.NewExecutor(store)

	won, err := ClaimSegmentReceiptItemID(ctx, q, rootM, rootS, cid, "line-42", "seg2", physM, physS)
	if err != nil || !won {
		t.Fatalf("first segment claim = (%v, %v), want (true, nil)", won, err)
	}
	// A second segment must lose the root lock and must not create another mirror.
	won, err = ClaimSegmentReceiptItemID(ctx, q, rootM, rootS, cid, "line-99", "seg3", physM, "phys-3")
	if err != nil || won {
		t.Fatalf("second segment claim = (%v, %v), want (false, nil)", won, err)
	}

	rootRows, err := store.AssistantShareReceipts(ctx, rootM, rootS)
	if err != nil {
		t.Fatal(err)
	}
	var rootItemID string
	for _, r := range rootRows {
		if r.ClientMsgID == cid {
			rootItemID = r.ItemID
		}
	}
	if rootItemID != assistantshare.SegmentClaimSentinel("seg2", "line-42") {
		t.Fatalf("root item_id = %q, want segment sentinel", rootItemID)
	}
	physRows, err := store.AssistantShareReceipts(ctx, physM, physS)
	if err != nil {
		t.Fatal(err)
	}
	var physItemID string
	for _, r := range physRows {
		if r.ClientMsgID == cid {
			physItemID = r.ItemID
		}
	}
	if physItemID != "line-42" {
		t.Fatalf("physical mirror item_id = %q, want line-42", physItemID)
	}

	// Echo mirror is best-effort and shares the same atomic lock semantics.
	if err := MirrorReceiptItemID(ctx, q, rootM, rootS, cid, "line-77", "seg2", physM, "phys-9"); err != nil {
		t.Fatal(err)
	}
	other, err := store.AssistantShareReceipts(ctx, physM, "phys-9")
	if err != nil {
		t.Fatal(err)
	}
	if len(other) != 0 {
		t.Fatalf("mirror after root lock occupied must not insert: %+v", other)
	}
}

func TestConversationDeletionRemovesSegmentMirrorReceipts(t *testing.T) {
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

	const rootM, rootS, physS, cid = "box-del-root", "del-root", "del-phys-2", "cmsg-del-1"
	if ok := RecordAssistantOwnerText(ctx, store, rootM, rootS, cid, "Delete me too."); !ok {
		t.Fatal("record root receipt failed")
	}
	q := db.NewExecutor(store)
	if _, err := ClaimSegmentReceiptItemID(ctx, q, rootM, rootS, cid, "line-42", "seg2", rootM, physS); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Exec(ctx,
		`INSERT INTO logical_conversations(machine_id,session_id,history) VALUES($1,$2,'hist')`,
		rootM, rootS); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Exec(ctx,
		`INSERT INTO conversation_segments(id,logical_machine,logical_session,ordinal,machine_id,session_id,engine,launcher,source_history,seq_offset,state)
		 VALUES('seg2',$1,$2,2,$1,$3,'claude','cli','hist',0,'active')`,
		rootM, rootS, physS); err != nil {
		t.Fatal(err)
	}

	if err := store.PutConversationDeletion(ctx, rootM, rootS, json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{rootM, rootS}, {rootM, physS}} {
		rows, err := store.AssistantShareReceipts(ctx, pair[0], pair[1])
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 0 {
			t.Fatalf("receipts for %s/%s survived deletion: %+v", pair[0], pair[1], rows)
		}
	}
}
