package devices

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/sharedelegation"
	"github.com/nwverse/persona/server/internal/assistantshare"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
)

// TestLoadAssistantSegmentsFromDBScopesRootAndMirroredReceiptKeys verifies the share loader keeps the logical-root
// receipt under the root physical pair and the write-once mirror under a later segment's physical pair, so the
// projection can verify both segments without a blind root-key fallback.
func TestLoadAssistantSegmentsFromDBScopesRootAndMirroredReceiptKeys(t *testing.T) {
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
	affected, err := sharedelegation.BackfillReceiptItemID(ctx, exec, rootMachine, rootSession, clientMsgID, "line-42")
	if err != nil || affected != 1 {
		t.Fatalf("backfill affected=%d err=%v, want 1", affected, err)
	}
	if err := sharedelegation.MirrorReceiptItemID(ctx, exec,
		rootMachine, rootSession, clientMsgID, "line-42", rootMachine, physSession); err != nil {
		t.Fatal(err)
	}
	// A second mirror is write-once and must not error or duplicate.
	if err := sharedelegation.MirrorReceiptItemID(ctx, exec,
		rootMachine, rootSession, clientMsgID, "line-42", rootMachine, physSession); err != nil {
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
	if receipts[rootKey] != "Root phrase" {
		t.Fatalf("root-scoped receipt key missing: %+v", receipts)
	}
	if receipts[physKey] != "Root phrase" {
		t.Fatalf("physical-segment mirror key missing: %+v", receipts)
	}
}
