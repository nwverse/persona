package integration_test

import (
	"context"
	"encoding/json"

	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestFeedCausalAnchorsAcrossHTTPRoutes(t *testing.T) {
	service, database := openTailService(t, chat)
	ctx := t.Context()
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	for _, row := range []db.FeedRow{
		{ID: "causal-1", Conversation: chat, At: at, Kind: "notice", TurnID: "u1", AfterItemID: "u1", Body: json.RawMessage(`{"text":"one"}`)},
		{ID: "causal-2", Conversation: chat, At: at.Add(time.Second), Kind: "notice", Body: json.RawMessage(`{"text":"two"}`)},
	} {
		must(t, database.AppendFeed(ctx, row))
	}
	var page struct {
		Items      []assistantwire.FeedItem `json:"items"`
		NextCursor string                   `json:"next_cursor"`
	}
	query := "paginate=1&since=" + url.QueryEscape(at.Add(-time.Minute).Format(time.RFC3339Nano))
	must(t, json.Unmarshal(getFeed(t, service, query, 200), &page))
	if len(page.Items) != 2 || page.NextCursor != "" {
		t.Fatalf("paged feed = %+v", page)
	}
	if page.Items[0].ID != "causal-1" || string(page.Items[0].TurnID) != "u1" || string(page.Items[0].AfterItemID) != "u1" ||
		page.Items[0].CausalSeq != 1 || page.Items[0].CausalEpoch != 1 {
		t.Fatalf("first paged item causal = %+v", page.Items[0])
	}
	if page.Items[1].ID != "causal-2" || page.Items[1].TurnID != "" || page.Items[1].AfterItemID != "" ||
		page.Items[1].CausalSeq != 2 || page.Items[1].CausalEpoch != 1 {
		t.Fatalf("second paged item causal = %+v", page.Items[1])
	}
	var tail struct {
		Items []assistantwire.FeedItem `json:"items"`
	}
	must(t, json.Unmarshal(getFeed(t, service, "tail=1&snapshot=0", 200), &tail))
	if len(tail.Items) != 1 || tail.Items[0].ID != "causal-2" || tail.Items[0].CausalSeq != 2 || tail.Items[0].CausalEpoch != 1 {
		t.Fatalf("tail causal = %+v", tail.Items)
	}

	// A pre-clear feed row with a high feed causal_seq and a clock-skewed future At must
	// be fenced by the persisted causal epoch after a clear, even when its feed sequence is
	// above the transcript clear_floor_seq and its timestamp is past clear_floor_at.
	skewAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	must(t, database.AppendFeed(ctx, db.FeedRow{ID: "pre-clear-skew", Conversation: chat, At: skewAt, Kind: "notice",
		Body: json.RawMessage(`{"text":"future skew"}`)}))
	preSkew, err := database.FeedItem(ctx, "pre-clear-skew")
	if err != nil || preSkew == nil || preSkew.CausalSeq <= 2 || preSkew.CausalEpoch != 1 {
		t.Fatalf("pre-clear skew row = %+v err=%v", preSkew, err)
	}

	// A committed direction clear exposes wire clear_floor_seq and atomically persists the
	// feed clear fence in the same transaction.
	must(t, database.AdoptConversation(ctx, machine, chat, "causal-source", "claude", "causal-source-history"))
	op := db.ConversationSwitch{OperationID: "causal-clear-op", ExpectedEpoch: 1, SourceSegment: "causal-source",
		Request: json.RawMessage(`{"direction_clear":{}}`)}
	must(t, database.BeginConversationSwitch(ctx, machine, chat, op))
	var target logwire.Segment
	target.ID = "causal-target"
	target.MachineID = machine
	target.SessionID = "causal-target-session"
	target.Engine = "claude"
	target.SourceHistory = "causal-target-history"
	must(t, database.PrepareConversationSegment(ctx, machine, chat, op.OperationID, target, db.SegmentRoute{}, 1))
	must(t, database.ActivateClearedConversationSegment(ctx, machine, chat, op.OperationID, 1, 1))
	logical, err := database.LogicalConversation(ctx, machine, chat)
	if err != nil || logical == nil || logical.ClearFloorSeq == nil || logical.ClearFloorAt == nil {
		t.Fatalf("clear floor seq/at: %+v %v", logical, err)
	}
	if preSkew.CausalSeq <= int64(*logical.ClearFloorSeq) {
		t.Fatalf("fixture did not exceed transcript clear floor: feed seq %d, transcript %d", preSkew.CausalSeq, *logical.ClearFloorSeq)
	}
	clearEpoch, clearBeforeSeq, err := database.FeedClearFence(ctx, chat)
	if err != nil || clearEpoch != 2 || clearBeforeSeq < preSkew.CausalSeq {
		t.Fatalf("clear fence = epoch %d beforeSeq %d err=%v, want epoch 2 beforeSeq >= %d", clearEpoch, clearBeforeSeq, err, preSkew.CausalSeq)
	}
	// Model clock skew: the clear floor timestamp is earlier than the pre-clear row's At,
	// so the old At-only window and transcript clear_floor_seq cannot fence it; the persisted
	// causal epoch and pre-clear feed maximum must.
	clearAt := skewAt.Add(-time.Hour)
	if err := database.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE conversation_switches SET updated_at=$1 WHERE logical_machine=$2 AND logical_session=$3 AND operation_id=$4`,
			clearAt, machine, chat, op.OperationID)
		return err
	}); err != nil {
		t.Fatalf("set clear floor timestamp: %v", err)
	}
	logical, err = database.LogicalConversation(ctx, machine, chat)
	if err != nil || logical == nil || logical.ClearFloorAt == nil || !logical.ClearFloorAt.Equal(clearAt) {
		t.Fatalf("skewed clear floor = %+v err=%v, want at %v", logical, err, clearAt)
	}
	must(t, database.AppendFeed(ctx, db.FeedRow{ID: "after-clear", Conversation: chat, At: logical.ClearFloorAt.Add(time.Second), Kind: "notice",
		Body: json.RawMessage(`{"text":"after"}`)}))
	post, err := database.FeedItem(ctx, "after-clear")
	if err != nil || post == nil || post.CausalEpoch < clearEpoch || post.CausalSeq <= clearBeforeSeq {
		t.Fatalf("post-clear row = %+v err=%v, fence epoch %d beforeSeq %d", post, err, clearEpoch, clearBeforeSeq)
	}
	var cleared struct {
		Items         []assistantwire.FeedItem `json:"items"`
		ClearFloorSeq *int                     `json:"clear_floor_seq"`
		ClearFloorAt  *time.Time               `json:"clear_floor_at"`
	}
	must(t, json.Unmarshal(getFeed(t, service, "tail=10&snapshot=0", 200), &cleared))
	if len(cleared.Items) != 1 || cleared.Items[0].ID != "after-clear" {
		t.Fatalf("cleared tail leaked pre-clear skew card: %+v", cleared)
	}
	if cleared.ClearFloorSeq == nil || *cleared.ClearFloorSeq != *logical.ClearFloorSeq ||
		cleared.ClearFloorAt == nil || cleared.Items[0].CausalEpoch < 2 || cleared.Items[0].CausalSeq <= clearBeforeSeq {
		t.Fatalf("cleared item causal = %+v, response clear_floor_seq=%v (logical %d), fence=%d/%d",
			cleared.Items[0], cleared.ClearFloorSeq, *logical.ClearFloorSeq, clearEpoch, clearBeforeSeq)
	}
	// Paged after-clear reads apply the same epoch fence.
	var pagedAfter struct {
		Items []assistantwire.FeedItem `json:"items"`
	}
	must(t, json.Unmarshal(getFeed(t, service, "paginate=1", 200), &pagedAfter))
	if len(pagedAfter.Items) != 1 || pagedAfter.Items[0].ID != "after-clear" {
		t.Fatalf("paged cleared feed leaked pre-clear skew card: %+v", pagedAfter)
	}
	for _, item := range append(cleared.Items, pagedAfter.Items...) {
		if slices.Contains([]string{"causal-1", "causal-2", "pre-clear-skew"}, item.ID) {
			t.Fatalf("pre-clear card %s leaked into default feed: %+v", item.ID, cleared)
		}
	}
}

func TestMarkFeedSentReturnAndBroadcastKeepCausalAnchor(t *testing.T) {
	service, database := openTailService(t, chat)
	ctx := t.Context()
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	must(t, database.AppendFeed(ctx, db.FeedRow{ID: "sent-card", Conversation: chat, At: at, Kind: "message", Ref: "inbox-item-1",
		TurnID: "turn-1", AfterItemID: "u1", Body: json.RawMessage(`{"draft":"hello"}`)}))
	stored, err := database.FeedItem(ctx, "sent-card")
	if err != nil || stored == nil || stored.CausalSeq <= 0 || stored.CausalEpoch <= 0 {
		t.Fatalf("seeded message card = %+v err=%v", stored, err)
	}
	patch, _ := json.Marshal(map[string]any{"sent_at": at.Add(time.Second), "sent": "hello"})
	var frames []assistantwire.FeedItem
	items, err := feedwindow.MarkSentItems(ctx, database, "message", "inbox-item-1", at.Add(time.Second), patch, true,
		func(_ context.Context, conversation string, item assistantwire.FeedItem) {
			if conversation != chat {
				t.Fatalf("broadcast conversation = %q, want %q", conversation, chat)
			}
			frames = append(frames, item)
		})
	if err != nil {
		t.Fatalf("MarkSentItems: %v", err)
	}
	if len(items) != 1 || items[0].ID != "sent-card" || string(items[0].TurnID) != "turn-1" ||
		string(items[0].AfterItemID) != "u1" || items[0].CausalSeq != stored.CausalSeq || items[0].CausalEpoch != stored.CausalEpoch {
		t.Fatalf("MarkFeedSent items = %+v, want stored anchor %+v", items, stored)
	}
	if len(frames) != 1 || frames[0].ID != items[0].ID || frames[0].CausalSeq != stored.CausalSeq ||
		frames[0].CausalEpoch != stored.CausalEpoch || frames[0].TurnID != items[0].TurnID || frames[0].AfterItemID != items[0].AfterItemID {
		t.Fatalf("broadcast frames = %+v, want returned item %+v", frames, items[0])
	}
	var page struct {
		Items []assistantwire.FeedItem `json:"items"`
	}
	must(t, json.Unmarshal(getFeed(t, service, "paginate=1", 200), &page))
	found := false
	for _, item := range page.Items {
		if item.ID != "sent-card" {
			continue
		}
		found = true
		if item.CausalSeq != stored.CausalSeq || item.CausalEpoch != stored.CausalEpoch || string(item.TurnID) != "turn-1" || string(item.AfterItemID) != "u1" {
			t.Fatalf("HTTP feed item causal = %+v, want stored anchor %+v", item, stored)
		}
	}
	if !found {
		t.Fatalf("HTTP feed missing sent card: %+v", page.Items)
	}
}
