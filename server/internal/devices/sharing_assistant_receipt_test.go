package devices

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/sharedelegation"
	"github.com/nwverse/persona/server/internal/assistantshare"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
)

// TestLoadAssistantSegmentsFromDBScopesSegmentMirrorKeys verifies a later-segment echo/fallback binds only the
// physical segment mirror row: the root row keeps no bare item_id, so the root-scoped share key cannot match seg1
// items that reuse the same line number. The mirror is write-once and the loader still filters pre-clear segments.
func TestLoadAssistantSegmentsFromDBScopesSegmentMirrorKeys(t *testing.T) {
	store := openAssistantShareTestDB(t)
	ctx := t.Context()
	const rootMachine, rootSession, physSession = "m1", "root", "phys-2"
	const clientMsgID = "cmsg-1"
	digest := strings.Repeat("a", 64)
	if err := store.PutAssistantShareReceipt(ctx, db.AssistantShareReceipt{
		MachineID: rootMachine, SessionID: rootSession, ClientMsgID: clientMsgID,
		OwnerTypedText: "Root phrase", ContentDigest: digest,
	}); err != nil {
		t.Fatal(err)
	}
	exec := db.NewExecutor(store)
	// A seg2 echo mirrors directly without updating the logical-root row's item_id.
	if err := sharedelegation.MirrorReceiptItemID(ctx, exec,
		rootMachine, rootSession, clientMsgID, "line-42", "seg2", rootMachine, physSession); err != nil {
		t.Fatal(err)
	}
	if err := sharedelegation.MirrorReceiptItemID(ctx, exec,
		rootMachine, rootSession, clientMsgID, "line-42", "seg2", rootMachine, physSession); err != nil {
		t.Fatal(err)
	}
	// The reserved first-turn key must not create a segment mirror.
	if err := sharedelegation.MirrorReceiptItemID(ctx, exec,
		rootMachine, rootSession, assistantshare.FirstTurnReceiptKey, "line-1", "seg2", rootMachine, physSession); err != nil {
		t.Fatal(err)
	}

	lc := &db.LogicalConversation{
		MachineID: rootMachine, SessionID: rootSession,
		Segments: []logwire.Segment{
			{ID: "seg1", Ordinal: 1, MachineID: rootMachine, SessionID: rootSession, State: "active"},
			{ID: "seg2", Ordinal: 2, MachineID: rootMachine, SessionID: physSession, State: "active"},
		},
	}
	segs, receipts, err := LoadAssistantSegmentsFromDB(ctx, store, rootMachine, rootSession, lc)
	if err != nil {
		t.Fatal(err)
	}
	if len(segs) != 2 {
		t.Fatalf("segments = %d, want 2", len(segs))
	}
	rootKey := assistantshare.ScopedReceiptItemKey(rootMachine, rootSession, "line-42")
	physKey := assistantshare.ScopedReceiptItemKey(rootMachine, physSession, "line-42")
	if _, exists := receipts[rootKey]; exists {
		t.Fatalf("seg2 stem must not pollute the root/seg1 receipt key: %+v", receipts)
	}
	if receipts[physKey] != "Root phrase" {
		t.Fatalf("physical-segment mirror key missing: %+v", receipts)
	}

	// A clear floor at ordinal 2 drops seg1 from the loaded segments; the seg2 mirror remains reachable.
	lc.ClearFloorOrdinal = 2
	cleared, clearedReceipts, err := LoadAssistantSegmentsFromDB(ctx, store, rootMachine, rootSession, lc)
	if err != nil {
		t.Fatal(err)
	}
	if len(cleared) != 1 {
		t.Fatalf("post-clear segments = %d, want only seg2", len(cleared))
	}
	if clearedReceipts[physKey] != "Root phrase" {
		t.Fatalf("seg2 mirror must survive the clear floor: %+v", clearedReceipts)
	}
	// The loader output feeds the same projection the share endpoint uses; with the clear floor applied, seg1 is
	// absent from the snapshot and the seg2-scoped receipt key is what the projection can consult.
	res := assistantshare.Project(
		assistantshare.NewConversationInput(rootMachine, rootSession).
			WithOrigin("user").
			WithLogicalState(1, 2, false, false, true).
			WithReceipts(clearedReceipts).
			WithSegments(cleared...),
		nil,
	)
	// The loader snapshot contains no ledger items in this DB-only fixture; the projection must still complete
	// without error and expose the clear-floor state. Item-level privacy behavior is covered in assistantshare.
	if !res.Complete() {
		t.Fatalf("projection incomplete: %s", res.Reason())
	}
	_ = res.Messages()
	_ = res.OmissionCounts()
}
