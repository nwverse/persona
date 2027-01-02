package devices

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/sharedelegation"
	"github.com/nwverse/persona/server/internal/assistantshare"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestLoadAssistantSegmentsFromDBShareProjection seeds real history/items for a two-segment logical conversation
// and runs the share projection. The later segment's mirrored receipt must verify its same-stem truncated item,
// while the root/seg1 same-stem item has no root receipt and must not be bypassed by the seg2 mirror.
func TestLoadAssistantSegmentsFromDBShareProjection(t *testing.T) {
	store := openAssistantShareTestDB(t)
	ctx := t.Context()
	const rootM, rootS, physS = "m1", "root", "phys-2"
	digest := strings.Repeat("a", 64)

	// Root receipt for the seg2 send; the segment claim writes the root sentinel lock and the phys-2 mirror.
	if err := store.PutAssistantShareReceipt(ctx, db.AssistantShareReceipt{
		MachineID: rootM, SessionID: rootS, ClientMsgID: "cmsg-seg2",
		OwnerTypedText: "Seg2 owned phrase", ContentDigest: digest,
	}); err != nil {
		t.Fatal(err)
	}
	// A separate root/seg1 receipt bound to the first segment's own stem.
	if err := store.PutAssistantShareReceipt(ctx, db.AssistantShareReceipt{
		MachineID: rootM, SessionID: rootS, ClientMsgID: "cmsg-seg1", ItemID: "line-1",
		OwnerTypedText: "Seg1 owned phrase", ContentDigest: digest,
	}); err != nil {
		t.Fatal(err)
	}
	q := db.NewExecutor(store)
	won, err := sharedelegation.ClaimSegmentReceiptItemID(ctx, q,
		rootM, rootS, "cmsg-seg2", "line-42", "seg2", rootM, physS)
	if err != nil || !won {
		t.Fatalf("segment claim = (%v, %v), want (true, nil)", won, err)
	}

	seedHistory := func(machine, session, history string, tail int) {
		t.Helper()
		coverage := `[{"from":0,"through":` + strconv.Itoa(tail) + `}]`
		if _, err := q.Exec(ctx,
			`INSERT INTO conversation_histories(machine_id,session_id,history,revision,coverage,tail_seq)
			 VALUES($1,$2,$3,0,$4::jsonb,$5)`,
			machine, session, history, coverage, tail); err != nil {
			t.Fatal(err)
		}
	}
	seedItem := func(machine, session, id string, seq int, complete bool, text, role, kind string) {
		t.Helper()
		it := proto.Item{ID: id, Seq: seq, Role: role, Kind: kind, Text: text}
		raw, err := json.Marshal(it)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := q.Exec(ctx,
			`INSERT INTO conversation_items(machine_id,session_id,item_id,seq,position,complete,source_bytes,payload)
			 VALUES($1,$2,$3,$4,0,$5,$6,$7)`,
			machine, session, id, seq, complete, len(raw), raw); err != nil {
			t.Fatal(err)
		}
	}

	seedHistory(rootM, rootS, "hist-1", 3)
	seedItem(rootM, rootS, "line-42#0", 1, false, "Seg1 same phrase", "user", proto.KindText)
	seedItem(rootM, rootS, "line-1#0", 2, true, "Seg1 owned phrase", "user", proto.KindText)
	seedItem(rootM, rootS, "reply-1", 3, true, "Seg1 reply", "assistant", proto.KindText)

	seedHistory(rootM, physS, "hist-2", 2)
	seedItem(rootM, physS, "line-42#0", 1, false, "Seg2 same phrase", "user", proto.KindText)
	seedItem(rootM, physS, "reply-2", 2, true, "Seg2 reply", "assistant", proto.KindText)

	lc := &db.LogicalConversation{
		MachineID: rootM, SessionID: rootS,
		Segments: []logwire.Segment{
			{ID: "seg1", Ordinal: 1, MachineID: rootM, SessionID: rootS, State: "active", SourceHistory: "hist-1"},
			{ID: "seg2", Ordinal: 2, MachineID: rootM, SessionID: physS, State: "active", SourceHistory: "hist-2"},
		},
	}

	runProjection := func(clearFloorOrdinal int) assistantshare.Result {
		lc.ClearFloorOrdinal = clearFloorOrdinal
		segs, receipts, err := LoadAssistantSegmentsFromDB(ctx, store, rootM, rootS, lc)
		if err != nil {
			t.Fatal(err)
		}
		return assistantshare.Project(
			assistantshare.NewConversationInput(rootM, rootS).
				WithOrigin("user").
				WithLogicalState(1, clearFloorOrdinal, false, false, true).
				WithReceipts(receipts).
				WithSegments(segs...),
			nil,
		)
	}

	// Without a clear floor both segments project. seg2's truncated line-42 is verified by its mirror; seg1's
	// same-stem truncated item has no root receipt and is omitted as incomplete.
	res := runProjection(0)
	if !res.Complete() {
		t.Fatalf("projection incomplete: %s omissions=%+v", res.Reason(), res.OmissionCounts())
	}
	texts := map[string]bool{}
	for _, msg := range res.Messages() {
		texts[msg.Message.Text] = true
	}
	if !texts["Seg2 owned phrase"] {
		t.Fatalf("seg2 mirrored receipt should verify line-42: %+v", res.Messages())
	}
	if texts["Seg1 same phrase"] {
		t.Fatalf("seg1 same-stem item must not be bypassed by the seg2 mirror: %+v", res.Messages())
	}
	if !texts["Seg1 owned phrase"] {
		t.Fatalf("seg1 own root receipt item should project: %+v", res.Messages())
	}

	// Clear floor ordinal 2 drops seg1; only the seg2 snapshot remains.
	cleared := runProjection(2)
	if !cleared.Complete() {
		t.Fatalf("cleared projection incomplete: %s", cleared.Reason())
	}
	clearedTexts := map[string]bool{}
	for _, msg := range cleared.Messages() {
		clearedTexts[msg.Message.Text] = true
	}
	if clearedTexts["Seg1 owned phrase"] || clearedTexts["Seg1 same phrase"] {
		t.Fatalf("seg1 must be excluded by the clear floor: %+v", cleared.Messages())
	}
	if !clearedTexts["Seg2 owned phrase"] {
		t.Fatalf("seg2 must survive the clear floor: %+v", cleared.Messages())
	}
}
