package transcript

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// These fixtures exercise AssistantReplyDelivery against the item shape a
// rotated logical segment presents to the transcript layer: every item id and
// every reference to a projected item carries the "segment:<segment-id>:"
// prefix that conversationlog.Segment.Project writes for an ordinal>1 segment.
// The runtime's agy_turn_end record links the round input by that same
// projected id once Segment.Project rewrites turn_duration.user_item_id; if the
// link stayed physical, supervisionRoundClosed compares mismatched ids and
// scans past the round's own close. The projection rewrite itself (including
// the TurnDuration link and copy-on-write) is locked in
// internal/conversationlog/segments_test.go.
func projectedSupervisionFixture(t *testing.T) (conv string, turn proto.TaskResultTurnID, items []proto.Item, wake1, reply1, dur1, wake2 proto.Item) {
	t.Helper()
	const segPrefix = "segment:seg-active:"
	conv = "conv-logical"
	turn = proto.TaskResultTurnID("feed_turn_result_0001")
	windowStart := time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)
	wake1At := windowStart.Add(time.Hour)
	replyAt := wake1At.Add(5 * time.Minute)
	wake2At := replyAt.Add(5 * time.Minute)

	items = []proto.Item{
		{
			ID: segPrefix + "wake-1#0", Seq: 1100, TS: wake1At, Role: "user", Kind: proto.KindText,
			Text:   "supervision wake for the completed read-only task",
			Source: &proto.MessageSource{Kind: proto.SourceSupervision, ConversationID: conv, TaskResultTurnID: turn},
		},
		{
			ID: segPrefix + "reply-1#1", Seq: 1101, TS: replyAt, Role: "assistant", Kind: proto.KindText,
			Text: "The read-only investigation is complete: the result is a confirmed test fixture outcome with a closed evidence chain.",
		},
		{
			ID: segPrefix + "reply-1#turn_duration", Seq: 1102, TS: replyAt.Add(time.Nanosecond), Role: "system", Kind: "turn_duration",
			TurnDuration: &proto.TurnDuration{
				DurationMS: 0, Source: "agy_turn_end", ParentUUID: "reply-1",
				UserItemID: segPrefix + "wake-1#0",
			},
		},
		{
			// A later cardless supervision wake (source carries only the kind),
			// still open while the supervisor retries the review.
			ID: segPrefix + "wake-2#0", Seq: 1103, TS: wake2At, Role: "user", Kind: proto.KindText,
			Text:   "cardless supervision wait",
			Source: &proto.MessageSource{Kind: proto.SourceSupervision},
		},
		{
			ID: segPrefix + "call-2#0", Seq: 1104, TS: wake2At.Add(time.Second), Role: "assistant", Kind: proto.KindToolUse,
			ToolUseID: segPrefix + "call-2", ToolName: "mcp__persona__task_review",
		},
	}
	return conv, turn, items, items[0], items[1], items[2], items[3]
}

// The canonical closure path: a visible final reply in the original
// conversation to the task's exact result wake, in a rotated segment whose
// closing turn_duration links the projected wake id.
func TestAssistantReplyDeliveryMatchesClosedRoundAcrossLogicalSegment(t *testing.T) {
	conv, turn, all, wake1, reply1, dur1, _ := projectedSupervisionFixture(t)
	round := all[:3] // wake + visible reply + its closing duration
	after := time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)

	rounds := supervisionRounds(round)
	if len(rounds) != 1 {
		t.Fatalf("expected one round, got %d", len(rounds))
	}
	if rounds[0][0].ID != wake1.ID {
		t.Fatalf("round start = %q, want projected wake %q", rounds[0][0].ID, wake1.ID)
	}
	if dur1.TurnDuration.UserItemID != rounds[0][0].ID {
		t.Fatalf("projected duration link %q does not match projected round start %q",
			dur1.TurnDuration.UserItemID, rounds[0][0].ID)
	}
	if !supervisionRoundClosed(rounds[0]) {
		t.Fatal("the round closed by its own turn_duration must classify as closed")
	}

	replyID, supervising := AssistantReplyDelivery(round, after, conv, turn)
	if replyID != reply1.ID {
		t.Fatalf("replyID = %q, want projected visible reply %q (supervising=%v)", replyID, reply1.ID, supervising)
	}
}

// A later open cardless wake must not hide the already-closed bound round's
// visible reply, and the open last round still proves live supervision for the
// reason/note closure path.
func TestAssistantReplyDeliveryWithOpenCardlessRoundAfterClosedSegmentRound(t *testing.T) {
	conv, turn, all, _, reply1, _, wake2 := projectedSupervisionFixture(t)
	after := time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)

	replyID, supervising := AssistantReplyDelivery(all, after, conv, turn)
	if replyID != reply1.ID {
		t.Fatalf("replyID = %q, want %q", replyID, reply1.ID)
	}
	if !supervising {
		t.Fatal("the open cardless last round with an empty source turn must count as supervising")
	}

	// The cardless round alone (wake + in-flight review tool call) is the exact
	// shape of the final retry: no bound turn id on the wake, round still open.
	cardless := all[3:]
	if cardless[0].ID != wake2.ID {
		t.Fatalf("fixture order changed: %q", cardless[0].ID)
	}
	rid, sup := AssistantReplyDelivery(cardless, after, conv, turn)
	if rid != "" || !sup {
		t.Fatalf("open cardless round must yield no reply but supervising=true, got rid=%q sup=%v", rid, sup)
	}
}

// An open last supervision round that names the bound result turn establishes
// the live-round proof used by the reason/note closure path, independent of
// the segment projection fix.
func TestAssistantReplyDeliveryOpenBoundRoundProvesSupervision(t *testing.T) {
	conv, turn, all, _, _, _, _ := projectedSupervisionFixture(t)
	after := time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)
	openBound := all[:2] // bound wake followed by the in-flight review tool call
	rid, supervising := AssistantReplyDelivery(openBound, after, conv, turn)
	if rid != "" || !supervising {
		t.Fatalf("open bound round: rid=%q supervising=%v, want empty reply and supervising=true", rid, supervising)
	}
}

func TestAssistantReplyDeliveryOpenSiblingSupervisionRound(t *testing.T) {
	conv := "conv-logical"
	targetTurn := proto.TaskResultTurnID("feed_turn_target")
	siblingTurn := proto.TaskResultTurnID("feed_turn_sibling")
	after := time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)
	wakeAt := after.Add(time.Minute)

	t.Run("open sibling-task supervision round in same conversation proves supervising", func(t *testing.T) {
		items := []proto.Item{
			{
				ID: "wake-sibling#0", Seq: 10, TS: wakeAt, Role: "user", Kind: proto.KindText,
				Text:   "supervision wake for sibling task",
				Source: &proto.MessageSource{Kind: proto.SourceSupervision, ConversationID: conv, TaskResultTurnID: siblingTurn},
			},
			{
				ID: "call#0", Seq: 11, TS: wakeAt.Add(time.Second), Role: "assistant", Kind: proto.KindToolUse,
				ToolUseID: "call-1", ToolName: "mcp__persona__task_review",
			},
		}
		rid, supervising := AssistantReplyDelivery(items, after, conv, targetTurn)
		if rid != "" || !supervising {
			t.Fatalf("open sibling round: rid=%q supervising=%v, want empty reply and supervising=true", rid, supervising)
		}
	})

	t.Run("closed sibling-task supervision round never satisfies visible reply", func(t *testing.T) {
		items := []proto.Item{
			{
				ID: "wake-sibling#0", Seq: 10, TS: wakeAt, Role: "user", Kind: proto.KindText,
				Text:   "supervision wake for sibling task",
				Source: &proto.MessageSource{Kind: proto.SourceSupervision, ConversationID: conv, TaskResultTurnID: siblingTurn},
			},
			{
				ID: "reply-sibling#0", Seq: 11, TS: wakeAt.Add(time.Second), Role: "assistant", Kind: proto.KindText,
				Text: "Sibling task finished cleanly.",
			},
			{
				ID: "end-sibling#0", Seq: 12, TS: wakeAt.Add(2 * time.Second), Role: "system", Kind: "turn_duration",
			},
		}
		rid, supervising := AssistantReplyDelivery(items, after, conv, targetTurn)
		if rid != "" || supervising {
			t.Fatalf("closed sibling round: rid=%q supervising=%v, want empty reply and supervising=false", rid, supervising)
		}
	})

	t.Run("open supervision round stamped for another conversation refuses", func(t *testing.T) {
		items := []proto.Item{
			{
				ID: "wake-other#0", Seq: 10, TS: wakeAt, Role: "user", Kind: proto.KindText,
				Text:   "supervision wake for another conversation",
				Source: &proto.MessageSource{Kind: proto.SourceSupervision, ConversationID: "other-conv", TaskResultTurnID: siblingTurn},
			},
		}
		rid, supervising := AssistantReplyDelivery(items, after, conv, targetTurn)
		if rid != "" || supervising {
			t.Fatalf("other-conversation open round: rid=%q supervising=%v, want empty reply and supervising=false", rid, supervising)
		}
	})

	t.Run("open non-supervision round refuses", func(t *testing.T) {
		items := []proto.Item{
			{
				ID: "user-chat#0", Seq: 10, TS: wakeAt, Role: "user", Kind: proto.KindText,
				Text:   "regular conversation message",
				Source: &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: conv},
			},
		}
		rid, supervising := AssistantReplyDelivery(items, after, conv, targetTurn)
		if rid != "" || supervising {
			t.Fatalf("non-supervision open round: rid=%q supervising=%v, want empty reply and supervising=false", rid, supervising)
		}
	})

	t.Run("open sibling supervision round followed by non-supervision round refuses", func(t *testing.T) {
		items := []proto.Item{
			{
				ID: "wake-sibling#0", Seq: 10, TS: wakeAt, Role: "user", Kind: proto.KindText,
				Text:   "supervision wake for sibling task",
				Source: &proto.MessageSource{Kind: proto.SourceSupervision, ConversationID: conv, TaskResultTurnID: siblingTurn},
			},
			{
				ID: "user-later#0", Seq: 11, TS: wakeAt.Add(time.Minute), Role: "user", Kind: proto.KindText,
				Text: "later user question",
			},
		}
		rid, supervising := AssistantReplyDelivery(items, after, conv, targetTurn)
		if rid != "" || supervising {
			t.Fatalf("non-last open supervision round: rid=%q supervising=%v, want empty reply and supervising=false", rid, supervising)
		}
	})
}

func TestIsSupervisionToolName(t *testing.T) {
	for _, tc := range []struct {
		name string
		want bool
	}{
		{name: "mcp__persona__task_review", want: true},
		{name: "mcp__persona__supervision_finish", want: true},
		{name: "mcp__persona__notify_user", want: true},
		{name: "mcp__persona__ask_user", want: true},
		{name: "task_review", want: true},
		{name: "supervision_finish", want: true},
		{name: "Bash", want: false},
		{name: "Read", want: false},
		{name: "mcp__other__task_review", want: false},
		{name: "", want: false},
	} {
		if got := IsSupervisionToolName(tc.name); got != tc.want {
			t.Errorf("IsSupervisionToolName(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}
