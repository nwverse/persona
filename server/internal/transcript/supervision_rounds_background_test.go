package transcript

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestSupervisionRoundVisibilitiesFoldedBackgroundRounds(t *testing.T) {
	t0 := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)
	closeItem := func(seq int) proto.Item {
		return proto.Item{Seq: seq, TS: t0.Add(time.Duration(seq) * time.Second), Kind: "turn_duration"}
	}
	toolUse := func(seq int, id, name, input string) proto.Item {
		return proto.Item{Seq: seq, TS: t0.Add(time.Duration(seq) * time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: id, ToolName: name, ToolInput: json.RawMessage(input)}
	}
	toolRes := func(seq int, id, text string, isErr bool) proto.Item {
		return proto.Item{Seq: seq, TS: t0.Add(time.Duration(seq) * time.Second), Role: "user", Kind: proto.KindToolResult, ToolUseID: id, Text: text, IsError: isErr}
	}

	t.Run("settled internal approval and conversation relay fold silently without visible reply", func(t *testing.T) {
		items := []proto.Item{
			{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Review the finished task", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
			toolUse(2, "rev1", "mcp__persona__task_review", `{"verdict":"accepted"}`),
			toolRes(3, "rev1", `{"background":true,"message":"accepted"}`, false),
			closeItem(4),
			{Seq: 5, TS: t0.Add(5 * time.Second), Role: "user", Kind: proto.KindText, Text: "Relay update from sibling chat", Source: &proto.MessageSource{Kind: proto.SourceConversation}},
			toolUse(6, "send1", "mcp__persona__conversation_send", `{"conversation_id":"peer","text":"ack"}`),
			toolRes(7, "send1", `{"ok":true}`, false),
			closeItem(8),
			{Seq: 9, TS: t0.Add(9 * time.Second), Role: "user", Kind: proto.KindText, Text: "Answer routed worker card", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
			toolUse(10, "ans1", "mcp__persona__interaction_answer", `{"id":"ix1","answer":"yes","finish_silent":true}`),
			toolRes(11, "ans1", `{"answered":true,"visibility":"silent","summary":"Answered worker card"}`, false),
			closeItem(12),
		}
		vis := SupervisionRoundVisibilities(items)
		if len(vis) != 3 {
			t.Fatalf("got %d rounds, want 3: %+v", len(vis), vis)
		}
		for i, v := range vis {
			if !v.Silent || !v.Closed {
				t.Errorf("round %d = %+v, want Silent=true Closed=true", i, v)
			}
		}
	})

	t.Run("work-folded clean background round stays silent while dirty work fold fails open", func(t *testing.T) {
		rawClean := []proto.Item{
			{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Relay status", Source: &proto.MessageSource{Kind: proto.SourceConversation}},
			toolUse(2, "t1", "Read", `{"file_path":"/tmp/a"}`),
			toolRes(3, "t1", "ok", false),
			toolUse(4, "t2", "Read", `{"file_path":"/tmp/b"}`),
			toolRes(5, "t2", "ok", false),
			closeItem(6),
		}
		foldedClean := FoldWork(rawClean)
		vis := SupervisionRoundVisibilities(foldedClean)
		if len(vis) != 1 || !vis[0].Silent || !vis[0].Closed {
			t.Fatalf("clean FoldWork background round = %+v, want Silent=true Closed=true", vis)
		}

		dirtyAlert := []proto.Item{
			{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Relay status", Source: &proto.MessageSource{Kind: proto.SourceConversation}},
			{Seq: 2, TS: t0.Add(2 * time.Second), Role: "assistant", Kind: proto.KindFold, Fold: &proto.Fold{
				Items: 4, Tools: 2, OwnerAlert: proto.FoldOwnerAlertAttempt, UnrecoveredError: proto.FoldErrorNone,
			}},
			closeItem(3),
		}
		if vis := SupervisionRoundVisibilities(dirtyAlert); len(vis) != 1 || vis[0].Silent {
			t.Fatalf("owner-alert FoldWork round = %+v, want Silent=false", vis)
		}

		dirtyErr := []proto.Item{
			{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Relay status", Source: &proto.MessageSource{Kind: proto.SourceConversation}},
			{Seq: 2, TS: t0.Add(2 * time.Second), Role: "assistant", Kind: proto.KindFold, Fold: &proto.Fold{
				Items: 4, Tools: 2, Errors: 1, OwnerAlert: proto.FoldOwnerAlertNone, UnrecoveredError: proto.FoldErrorUnrecovered,
			}},
			closeItem(3),
		}
		if vis := SupervisionRoundVisibilities(dirtyErr); len(vis) != 1 || vis[0].Silent {
			t.Fatalf("unrecovered-error FoldWork round = %+v, want Silent=false", vis)
		}
	})

	t.Run("fail-open negatives never classify as silent", func(t *testing.T) {
		cases := []struct {
			name  string
			items []proto.Item
		}{
			{
				name: "conversation relay with visible formal reply",
				items: []proto.Item{
					{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Relay from peer", Source: &proto.MessageSource{Kind: proto.SourceConversation}},
					{Seq: 2, TS: t0.Add(2 * time.Second), Role: "assistant", Kind: proto.KindText, Text: "Here is the summary for the user."},
					closeItem(3),
				},
			},
			{
				name: "owner-quoted conversation relay",
				items: []proto.Item{
					{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Owner quoted relay", Source: &proto.MessageSource{Kind: proto.SourceConversation, OwnerQuoted: true}},
					toolUse(2, "t1", "Read", `{}`),
					toolRes(3, "t1", "ok", false),
					closeItem(4),
				},
			},
			{
				name: "owner-subscribed notice",
				items: []proto.Item{
					{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Subscribed notice", Source: &proto.MessageSource{Kind: proto.SourceNotice, OwnerSubscribed: true}},
					toolUse(2, "t1", "Read", `{}`),
					toolRes(3, "t1", "ok", false),
					closeItem(4),
				},
			},
			{
				name: "supervision visibility user",
				items: []proto.Item{
					{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Supervise", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
					toolUse(2, "fin", "mcp__persona__supervision_finish", `{"visibility":"user","summary":"Need user"}`),
					toolRes(3, "fin", `{"visibility":"user","summary":"Need user"}`, false),
					closeItem(4),
				},
			},
			{
				name: "refused supervision_finish receipt",
				items: []proto.Item{
					{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Supervise", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
					toolUse(2, "fin", "mcp__persona__supervision_finish", `{"visibility":"silent","summary":"Done"}`),
					toolRes(3, "fin", `{"visibility":"silent","downgraded":true}`, false),
					closeItem(4),
				},
			},
			{
				name: "ask_user in background round",
				items: []proto.Item{
					{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Supervise", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
					toolUse(2, "ask", "mcp__persona__ask_user", `{"question":"Proceed?"}`),
					toolRes(3, "ask", `{"id":"q1"}`, false),
					closeItem(4),
				},
			},
			{
				name: "owner ask_escalate in background round",
				items: []proto.Item{
					{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Supervise", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
					toolUse(2, "esc", "mcp__persona__ask_escalate", `{"question":"Need owner"}`),
					toolRes(3, "esc", `{"background":false,"sent":true}`, false),
					closeItem(4),
				},
			},
			{
				name: "notify_user P0 in background round",
				items: []proto.Item{
					{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Patrol", Source: &proto.MessageSource{Kind: proto.SourcePatrol, Title: "patrol"}},
					toolUse(2, "n1", "mcp__persona__notify_user", `{"push_level":"P0","text":"Alert"}`),
					toolRes(3, "n1", `{"sent":true}`, false),
					closeItem(4),
				},
			},
			{
				name: "task_review accepted without background:true",
				items: []proto.Item{
					{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Review", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
					toolUse(2, "rev", "mcp__persona__task_review", `{"verdict":"accepted"}`),
					toolRes(3, "rev", `{"background":false,"message":"accepted"}`, false),
					closeItem(4),
				},
			},
			{
				name: "unrecovered tool error in background round",
				items: []proto.Item{
					{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Relay", Source: &proto.MessageSource{Kind: proto.SourceConversation}},
					toolUse(2, "b1", "Bash", `{"command":"false"}`),
					toolRes(3, "b1", "exit status 1", true),
					closeItem(4),
				},
			},
			{
				name: "interrupted background round",
				items: []proto.Item{
					{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Relay", Source: &proto.MessageSource{Kind: proto.SourceConversation}},
					{Seq: 2, TS: t0.Add(2 * time.Second), Role: "system", Kind: proto.KindNotice, Text: InterruptedNotice},
					closeItem(3),
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				vis := SupervisionRoundVisibilities(tc.items)
				if len(vis) != 1 || vis[0].Silent {
					t.Fatalf("%s: vis = %+v, want Silent=false", tc.name, vis)
				}
			})
		}
	})
}
