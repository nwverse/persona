package turnread

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func text(role, value string) proto.Item {
	return proto.Item{Kind: proto.KindText, Role: role, Text: value}
}
func TestSplitLastTurn(t *testing.T) {
	q := text("user", "排队的")
	q.Queued = true
	items := []proto.Item{text("user", "做 A"), text("assistant", "A 做完了"), text("user", "好了吗？"), q, text("assistant", "好了")}
	earlier, last := SplitLastTurn(items)
	if len(earlier) != 2 || len(last) != 3 {
		t.Fatalf("earlier %d, last %d", len(earlier), len(last))
	}
	if earlier, last := SplitLastTurn(items[:2]); earlier != nil || len(last) != 2 {
		t.Fatalf("one turn: %v / %v", earlier, last)
	}
	// B01: coalesced entry (u#0 owner + u#1 patrol on same Seq) preserves owner block inside last turn.
	coalesced := []proto.Item{
		{ID: "p1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Older turn"},
		{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Old reply"},
		{ID: "u#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: "Owner private prompt", ClientMsgID: "owner-1"},
		{ID: "u#1", Seq: 10, Role: "user", Kind: proto.KindText, Text: "Patrol prompt", Source: &proto.MessageSource{Kind: proto.SourcePatrol, ScheduleRunID: "run-1"}},
		{ID: "a2", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "Private owner answer"},
	}
	earlyC, lastC := SplitLastTurn(coalesced)
	if len(earlyC) != 2 || len(lastC) != 3 || lastC[0].ID != "u#0" {
		t.Fatalf("B01: SplitLastTurn dropped coalesced owner block: earlier=%d last=%+v", len(earlyC), lastC)
	}
	// R9-01: intervening tool_result inside the same multipart transcript entry must not cut off u#0 owner block.
	intervening := []proto.Item{
		{ID: "p1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Older turn"},
		{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Old reply"},
		{ID: "u#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: "Owner private prompt", ClientMsgID: "owner-1"},
		{ID: "u#1", Seq: 10, Role: "user", Kind: proto.KindToolResult, ToolUseID: "t1", Text: "ok"},
		{ID: "u#2", Seq: 10, Role: "user", Kind: proto.KindText, Text: "Patrol prompt", Source: &proto.MessageSource{Kind: proto.SourcePatrol, ScheduleRunID: "run-1"}},
		{ID: "a2", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "Private owner answer"},
	}
	earlyI, lastI := SplitLastTurn(intervening)
	if len(earlyI) != 2 || len(lastI) != 4 || lastI[0].ID != "u#0" {
		t.Fatalf("R9-01: SplitLastTurn dropped coalesced owner block across tool_result: earlier=%d last=%+v", len(earlyI), lastI)
	}
	// Picture-only and file-only user turns begin a new turn; tool-result images and queued pictures do not.
	picTurn := []proto.Item{
		{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Older turn"},
		{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Old reply"},
		{ID: "u2#0", Seq: 3, Role: "user", Kind: proto.KindImage, Image: &proto.Image{Mime: "image/png", Lazy: true}},
		{ID: "u2#1", Seq: 3, Role: "user", Kind: proto.KindImage, Image: &proto.Image{Mime: "image/jpeg", Lazy: true}},
		{ID: "t1#0", Seq: 4, Role: "user", Kind: proto.KindImage, ToolUseID: "call-1", Image: &proto.Image{Mime: "image/png", Lazy: true}},
		{ID: "q1#0", Seq: 5, Role: "user", Kind: proto.KindImage, Queued: true, Image: &proto.Image{Mime: "image/png", Lazy: true}},
		{ID: "a2#0", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "Looks good."},
	}
	earlyP, lastP := SplitLastTurn(picTurn)
	if len(earlyP) != 2 || len(lastP) != 5 || lastP[0].ID != "u2#0" {
		t.Fatalf("picture-only turn: earlier=%d last=%+v", len(earlyP), lastP)
	}
	// Non-owner picture-only turn splits away from an earlier owner text turn.
	schedPic := []proto.Item{
		{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Owner prompt"},
		{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Owner reply"},
		{ID: "u2#0", Seq: 3, Role: "user", Kind: proto.KindImage, Image: &proto.Image{Mime: "image/png", Lazy: true},
			Source: &proto.MessageSource{Kind: proto.SourceScheduledTask, Title: "Nightly"}},
		{ID: "a2#0", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "Automated reply"},
	}
	earlyS, lastS := SplitLastTurn(schedPic)
	if len(earlyS) != 2 || len(lastS) != 2 || lastS[0].ID != "u2#0" {
		t.Fatalf("scheduled picture-only turn: earlier=%d last=%+v", len(earlyS), lastS)
	}
	// Coalesced owner image + patrol text on the same Seq keeps the owner image inside the last turn.
	coalescedImg := []proto.Item{
		{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Older turn"},
		{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Old reply"},
		{ID: "u2#0", Seq: 10, Role: "user", Kind: proto.KindImage, Image: &proto.Image{Mime: "image/png", Lazy: true}},
		{ID: "u2#1", Seq: 10, Role: "user", Kind: proto.KindText, Text: "Patrol prompt", Source: &proto.MessageSource{Kind: proto.SourcePatrol, ScheduleRunID: "run-1"}},
		{ID: "a2#0", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "Reply"},
	}
	earlyCI, lastCI := SplitLastTurn(coalescedImg)
	if len(earlyCI) != 2 || len(lastCI) != 3 || lastCI[0].ID != "u2#0" {
		t.Fatalf("coalesced owner image: earlier=%d last=%+v", len(earlyCI), lastCI)
	}
	// File-only user turn (<persona-file>) splits at the file message.
	fileTurn := []proto.Item{
		{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Older turn"},
		{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Old reply"},
		{ID: "u2#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: `<persona-file path="/home/example/report.pdf"/>`},
		{ID: "a2#0", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "Read it."},
	}
	earlyF, lastF := SplitLastTurn(fileTurn)
	if len(earlyF) != 2 || len(lastF) != 2 || lastF[0].ID != "u2#0" {
		t.Fatalf("file-only turn: earlier=%d last=%+v", len(earlyF), lastF)
	}
}
