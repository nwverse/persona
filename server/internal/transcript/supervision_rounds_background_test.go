package transcript

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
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

		unknownScope := []proto.Item{
			{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Relay status", Source: &proto.MessageSource{Kind: proto.SourceConversation}},
			{Seq: 2, TS: t0.Add(2 * time.Second), Role: "assistant", Kind: proto.KindFold, Fold: &proto.Fold{
				Scope: proto.FoldScope("future_scope"), Items: 4, Tools: 2, OwnerAlert: proto.FoldOwnerAlertNone, UnrecoveredError: proto.FoldErrorNone,
			}},
			closeItem(3),
		}
		if vis := SupervisionRoundVisibilities(unknownScope); len(vis) != 1 || vis[0].Silent {
			t.Fatalf("unknown fold scope round = %+v, want Silent=false", vis)
		}

		// Pre-upgrade node work folds that contain supervision_finish, interaction_answer, persona_call, or missing/capped
		// tool_names must fail closed even when owner_alert is explicitly "none".
		for _, tc := range []struct {
			name string
			fold proto.Fold
		}{
			{
				name: "legacy fold with interaction_answer",
				fold: proto.Fold{Items: 4, Tools: 2, ToolNames: []string{"Read", "mcp__persona__interaction_answer"}, OwnerAlert: proto.FoldOwnerAlertNone, UnrecoveredError: proto.FoldErrorNone},
			},
			{
				name: "legacy fold with supervision_finish",
				fold: proto.Fold{Items: 4, Tools: 2, ToolNames: []string{"Read", "mcp__persona__supervision_finish"}, OwnerAlert: proto.FoldOwnerAlertNone, UnrecoveredError: proto.FoldErrorNone},
			},
			{
				name: "legacy fold with phone_notify",
				fold: proto.Fold{Items: 4, Tools: 2, ToolNames: []string{"Read", "mcp__persona__phone_notify"}, OwnerAlert: proto.FoldOwnerAlertNone, UnrecoveredError: proto.FoldErrorNone},
			},
			{
				name: "legacy fold with persona_call dispatcher",
				fold: proto.Fold{Items: 4, Tools: 2, ToolNames: []string{"Read", "mcp__persona__persona_call"}, OwnerAlert: proto.FoldOwnerAlertNone, UnrecoveredError: proto.FoldErrorNone},
			},
			{
				name: "legacy fold with missing tool_names",
				fold: proto.Fold{Items: 4, Tools: 2, OwnerAlert: proto.FoldOwnerAlertNone, UnrecoveredError: proto.FoldErrorNone},
			},
			{
				name: "legacy fold with capped tool_names",
				fold: proto.Fold{Items: 20, Tools: 10, ToolNames: []string{"T1", "T2", "T3", "T4", "T5", "T6", "T7", "T8", "T9", "T10"}, OwnerAlert: proto.FoldOwnerAlertNone, UnrecoveredError: proto.FoldErrorNone},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := tc.fold
				legacy := []proto.Item{
					{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Supervise", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
					{Seq: 2, TS: t0.Add(2 * time.Second), Role: "assistant", Kind: proto.KindFold, Fold: &f},
					closeItem(3),
				}
				if vis := SupervisionRoundVisibilities(legacy); len(vis) != 1 || vis[0].Silent {
					t.Fatalf("%s: vis = %+v, want Silent=false", tc.name, vis)
				}
			})
		}

		// A phone_notify call carrying owner_quote must fail open identically for raw and FoldWork pages.
		quotedPhoneNotify := []proto.Item{
			{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Patrol", Source: &proto.MessageSource{Kind: proto.SourcePatrol, Title: "patrol"}},
			toolUse(2, "r1", "Read", `{"file_path":"/tmp/a"}`),
			toolRes(3, "r1", "ok", false),
			toolUse(4, "pn1", "mcp__persona__phone_notify", `{"title":"Alert","body":"Ready","owner_quote":"Tell me when ready"}`),
			toolRes(5, "pn1", `{"sent":true}`, false),
			closeItem(6),
		}
		if vis := SupervisionRoundVisibilities(quotedPhoneNotify); len(vis) != 1 || vis[0].Silent {
			t.Fatalf("raw phone_notify with owner_quote = %+v, want Silent=false", vis)
		}
		if vis := SupervisionRoundVisibilities(FoldWork(quotedPhoneNotify)); len(vis) != 1 || vis[0].Silent {
			t.Fatalf("folded phone_notify with owner_quote = %+v, want Silent=false", vis)
		}

		// An errored interaction_answer that is retried successfully inside a FoldWork run must still fail open
		// identically for raw and FoldWork pages.
		retriedAnswer := []proto.Item{
			{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Supervise", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
			toolUse(2, "ans1", "mcp__persona__interaction_answer", `{"id":"ix1","answer":"yes"}`),
			toolRes(3, "ans1", `temporary failure`, true),
			toolUse(4, "ans2", "mcp__persona__interaction_answer", `{"id":"ix1","answer":"yes"}`),
			toolRes(5, "ans2", `{"answered":true}`, false),
			closeItem(6),
		}
		if vis := SupervisionRoundVisibilities(retriedAnswer); len(vis) != 1 || vis[0].Silent {
			t.Fatalf("raw retried errored interaction_answer = %+v, want Silent=false", vis)
		}
		if vis := SupervisionRoundVisibilities(FoldWork(retriedAnswer)); len(vis) != 1 || vis[0].Silent {
			t.Fatalf("folded retried errored interaction_answer = %+v, want Silent=false", vis)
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
			{
				name: "interaction_answer finish_silent with malformed receipt",
				items: []proto.Item{
					{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Supervise", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
					toolUse(2, "ans", "mcp__persona__interaction_answer", `{"id":"ix1","answer":"yes","finish_silent":true}`),
					toolRes(3, "ans", `not-json`, false),
					closeItem(4),
				},
			},
			{
				name: "interaction_answer finish_silent with empty receipt",
				items: []proto.Item{
					{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Supervise", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
					toolUse(2, "ans", "mcp__persona__interaction_answer", `{"id":"ix1","answer":"yes","finish_silent":true}`),
					toolRes(3, "ans", ``, false),
					closeItem(4),
				},
			},
			{
				name: "interaction_answer finish_silent with clipped receipt",
				items: []proto.Item{
					{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Supervise", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
					toolUse(2, "ans", "mcp__persona__interaction_answer", `{"id":"ix1","answer":"yes","finish_silent":true}`),
					{Seq: 3, TS: t0.Add(3 * time.Second), Role: "user", Kind: proto.KindToolResult, ToolUseID: "ans", Text: `{"visibility":"silent"}`, FullSize: 999},
					closeItem(4),
				},
			},
			{
				name: "interaction_answer with clipped input and non-silent receipt",
				items: []proto.Item{
					{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Supervise", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
					{Seq: 2, TS: t0.Add(2 * time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "ans", ToolName: "mcp__persona__interaction_answer", ToolInput: json.RawMessage(`{"zz_persona_clipped":true}`)},
					toolRes(3, "ans", `{"answered":true}`, false),
					closeItem(4),
				},
			},
			{
				name: "phone_notify with clipped input",
				items: []proto.Item{
					{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Patrol", Source: &proto.MessageSource{Kind: proto.SourcePatrol, Title: "patrol"}},
					{Seq: 2, TS: t0.Add(2 * time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "pn", ToolName: "mcp__persona__phone_notify", ToolInput: json.RawMessage(`{"title":"Alert","zz_persona_clipped":true}`)},
					toolRes(3, "pn", `{"sent":true}`, false),
					closeItem(4),
				},
			},
			{
				name: "phone_notify with incomplete stored input",
				items: []proto.Item{
					{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Patrol", Source: &proto.MessageSource{Kind: proto.SourcePatrol, Title: "patrol"}},
					{Seq: 2, TS: t0.Add(2 * time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "pn", ToolName: "mcp__persona__phone_notify", ToolInput: json.RawMessage(`{"title":"Alert"}`), FullSize: 4096},
					toolRes(3, "pn", `{"sent":true}`, false),
					closeItem(4),
				},
			},
			{
				name: "external watch wake followup without owner_subscribed flag",
				items: []proto.Item{
					{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "<persona_inbox_event>evt-1</persona_inbox_event>\nA watch rule matched.", Source: &proto.MessageSource{Kind: proto.SourceFollowup, Title: "Release watch"}},
					toolUse(2, "t1", "Read", `{}`),
					toolRes(3, "t1", "ok", false),
					closeItem(4),
				},
			},
			{
				name: "queued external watch wake notice without owner_subscribed flag",
				items: []proto.Item{
					{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "<persona_inbox_event>evt-1</persona_inbox_event>\nA watch rule matched.", Source: &proto.MessageSource{Kind: proto.SourceNotice, Title: "Release watch"}},
					toolUse(2, "t1", "Read", `{}`),
					toolRes(3, "t1", "ok", false),
					closeItem(4),
				},
			},
			{
				name: "owner-subscribed external watch wake followup",
				items: []proto.Item{
					{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "<persona_inbox_event>evt-1</persona_inbox_event>\nA watch rule matched.", Source: &proto.MessageSource{Kind: proto.SourceFollowup, Title: "Release watch", OwnerSubscribed: true}},
					toolUse(2, "t1", "Read", `{}`),
					toolRes(3, "t1", "ok", false),
					closeItem(4),
				},
			},
			{
				name: "phone_notify with malformed input",
				items: []proto.Item{
					{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Patrol", Source: &proto.MessageSource{Kind: proto.SourcePatrol, Title: "patrol"}},
					{Seq: 2, TS: t0.Add(2 * time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "pn", ToolName: "mcp__persona__phone_notify", ToolInput: json.RawMessage(`{invalid`)},
					toolRes(3, "pn", `{"sent":true}`, false),
					closeItem(4),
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

// TestSupervisionRoundVisibilitiesBackgroundGateRapid checks the fail-open and
// FoldWork-equivalence invariants of the background round visibility gate.
// Recorded failing example covered above: an interaction_answer(finish_silent:true)
// paired with an empty or malformed tool result previously bypassed supervisionFinishReceipt
// and classified as Silent=true.
func TestSupervisionRoundVisibilitiesBackgroundGateRapid(t *testing.T) {
	t0 := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)
	rapid.Check(t, func(rt *rapid.T) {
		openingKind := rapid.SampledFrom([]string{
			"owner_plain",
			"owner_quoted_conv",
			"owner_subscribed_notice",
			"external_watch_wake_legacy",
			"external_watch_wake_queued_notice",
			"external_watch_wake_subscribed",
			proto.SourceSupervision,
			proto.SourceConversation,
			proto.SourcePatrol,
			proto.SourceScheduledTask,
			proto.SourceNotice,
		}).Draw(rt, "openingKind")

		var opening proto.Item
		ownerProtected := false
		switch openingKind {
		case "owner_plain":
			opening = proto.Item{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Do this for me"}
			ownerProtected = true
		case "owner_quoted_conv":
			opening = proto.Item{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Owner quoted", Source: &proto.MessageSource{Kind: proto.SourceConversation, OwnerQuoted: true}}
			ownerProtected = true
		case "owner_subscribed_notice":
			opening = proto.Item{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Owner subscribed", Source: &proto.MessageSource{Kind: proto.SourceNotice, OwnerSubscribed: true}}
			ownerProtected = true
		case "external_watch_wake_legacy":
			opening = proto.Item{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "<persona_inbox_event>evt-1</persona_inbox_event>\nA watch rule matched.", Source: &proto.MessageSource{Kind: proto.SourceFollowup, Title: "Release watch"}}
			ownerProtected = true
		case "external_watch_wake_queued_notice":
			opening = proto.Item{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "<persona_inbox_event>evt-1</persona_inbox_event>\nA watch rule matched.", Source: &proto.MessageSource{Kind: proto.SourceNotice, Title: "Release watch"}}
			ownerProtected = true
		case "external_watch_wake_subscribed":
			opening = proto.Item{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "<persona_inbox_event>evt-1</persona_inbox_event>\nA watch rule matched.", Source: &proto.MessageSource{Kind: proto.SourceFollowup, Title: "Release watch", OwnerSubscribed: true}}
			ownerProtected = true
		case proto.SourcePatrol:
			opening = proto.Item{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Patrol tick", Source: &proto.MessageSource{Kind: proto.SourcePatrol, Title: "patrol"}}
		default:
			opening = proto.Item{Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Background input", Source: &proto.MessageSource{Kind: openingKind}}
		}

		items := []proto.Item{opening}
		seq := 2
		add := func(it proto.Item) {
			it.Seq = seq
			it.TS = t0.Add(time.Duration(seq) * time.Second)
			items = append(items, it)
			seq++
		}

		// Add 0..4 clean internal tool pairs (enough to trigger FoldWork when >= 2 pairs).
		cleanPairs := rapid.IntRange(0, 4).Draw(rt, "cleanPairs")
		for i := range cleanPairs {
			id := "clean" + string(rune('a'+i))
			add(proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: id, ToolName: "Read", ToolInput: json.RawMessage(`{"file_path":"/tmp/x"}`)})
			add(proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: id, Text: "ok"})
		}

		hazard := rapid.SampledFrom([]string{
			"none",
			"formal_reply",
			"visibility_user",
			"notify_user_p0",
			"phone_notify_owner_quote",
			"phone_notify_unverifiable",
			"ask_user",
			"ask_escalate_owner",
			"review_non_background",
			"tool_error",
			"interrupted",
			"unverified_interaction_answer_silent",
			"retried_errored_interaction_answer",
			"downgraded_interaction_answer",
			"downgraded_supervision_finish",
			"settled_internal_review",
			"verified_silent_finish",
		}).Draw(rt, "hazard")

		mustFailOpen := ownerProtected
		switch hazard {
		case "formal_reply":
			add(proto.Item{Role: "assistant", Kind: proto.KindText, Text: "Summary for the owner."})
			mustFailOpen = true
		case "visibility_user":
			add(proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "h1", ToolName: "mcp__persona__supervision_finish", ToolInput: json.RawMessage(`{"visibility":"user","summary":"Need owner"}`)})
			add(proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: "h1", Text: `{"visibility":"user","summary":"Need owner"}`})
			mustFailOpen = true
		case "notify_user_p0":
			add(proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "h1", ToolName: "mcp__persona__notify_user", ToolInput: json.RawMessage(`{"push_level":"P0","text":"Urgent"}`)})
			add(proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: "h1", Text: `{"sent":true}`})
			mustFailOpen = true
		case "phone_notify_owner_quote":
			add(proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "h1", ToolName: "mcp__persona__phone_notify", ToolInput: json.RawMessage(`{"title":"Alert","body":"Ready","owner_quote":"Tell me when ready"}`)})
			add(proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: "h1", Text: `{"sent":true}`})
			mustFailOpen = true
		case "phone_notify_unverifiable":
			badKind := rapid.SampledFrom([]string{"clipped", "incomplete", "malformed"}).Draw(rt, "phoneNotifyBadKind")
			use := proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "h1", ToolName: "mcp__persona__phone_notify", ToolInput: json.RawMessage(`{"title":"Alert"}`)}
			switch badKind {
			case "clipped":
				use.ToolInput = json.RawMessage(`{"title":"Alert","zz_persona_clipped":true}`)
			case "incomplete":
				use.FullSize = 4096
			case "malformed":
				use.ToolInput = json.RawMessage(`{invalid`)
			}
			add(use)
			add(proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: "h1", Text: `{"sent":true}`})
			mustFailOpen = true
		case "ask_user":
			add(proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "h1", ToolName: "mcp__persona__ask_user", ToolInput: json.RawMessage(`{"question":"Confirm?"}`)})
			add(proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: "h1", Text: `{"id":"q1"}`})
			mustFailOpen = true
		case "ask_escalate_owner":
			add(proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "h1", ToolName: "mcp__persona__ask_escalate", ToolInput: json.RawMessage(`{"question":"Escalate"}`)})
			add(proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: "h1", Text: `{"background":false}`})
			mustFailOpen = true
		case "review_non_background":
			add(proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "h1", ToolName: "mcp__persona__task_review", ToolInput: json.RawMessage(`{"verdict":"accepted"}`)})
			add(proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: "h1", Text: `{"background":false,"message":"accepted"}`})
			mustFailOpen = true
		case "tool_error":
			add(proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "h1", ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"false"}`)})
			add(proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: "h1", Text: "exit 1", IsError: true})
			mustFailOpen = true
		case "interrupted":
			add(proto.Item{Role: "system", Kind: proto.KindNotice, Text: InterruptedNotice})
			mustFailOpen = true
		case "unverified_interaction_answer_silent":
			add(proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "h1", ToolName: "mcp__persona__interaction_answer", ToolInput: json.RawMessage(`{"id":"ix1","answer":"ok","finish_silent":true}`)})
			badReceipt := rapid.SampledFrom([]string{"", "not-json", `{"answered":true}`}).Draw(rt, "badReceipt")
			add(proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: "h1", Text: badReceipt})
			mustFailOpen = true
		case "retried_errored_interaction_answer":
			add(proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "h1", ToolName: "mcp__persona__interaction_answer", ToolInput: json.RawMessage(`{"id":"ix1","answer":"ok"}`)})
			add(proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: "h1", Text: "err", IsError: true})
			add(proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "h2", ToolName: "mcp__persona__interaction_answer", ToolInput: json.RawMessage(`{"id":"ix1","answer":"ok"}`)})
			add(proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: "h2", Text: `{"answered":true}`})
			mustFailOpen = true
		case "downgraded_interaction_answer":
			add(proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "h1", ToolName: "mcp__persona__interaction_answer", ToolInput: json.RawMessage(`{"id":"ix1","answer":"ok"}`)})
			add(proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: "h1", Text: `{"answered":true,"visibility":"silent","downgraded":true}`})
			mustFailOpen = true
		case "downgraded_supervision_finish":
			add(proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "h1", ToolName: "mcp__persona__supervision_finish", ToolInput: json.RawMessage(`{"visibility":"silent","summary":"Done"}`)})
			add(proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: "h1", Text: `{"visibility":"silent","downgraded":true}`})
			mustFailOpen = true
		case "settled_internal_review":
			add(proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "h1", ToolName: "mcp__persona__task_review", ToolInput: json.RawMessage(`{"verdict":"accepted"}`)})
			add(proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: "h1", Text: `{"background":true,"message":"accepted"}`})
		case "verified_silent_finish":
			add(proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "h1", ToolName: "mcp__persona__supervision_finish", ToolInput: json.RawMessage(`{"visibility":"silent","summary":"Done"}`)})
			add(proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: "h1", Text: `{"visibility":"silent","summary":"Done"}`})
		}

		add(proto.Item{Kind: "turn_duration"})

		rawVis := SupervisionRoundVisibilities(items)
		foldedVis := SupervisionRoundVisibilities(FoldWork(items))
		if len(rawVis) != 1 || len(foldedVis) != 1 {
			rt.Fatalf("expected 1 round: raw=%+v folded=%+v", rawVis, foldedVis)
		}
		if mustFailOpen {
			if rawVis[0].Silent || foldedVis[0].Silent {
				rt.Fatalf("hazard=%s opening=%s must fail open: raw=%+v folded=%+v", hazard, openingKind, rawVis[0], foldedVis[0])
			}
			return
		}
		if !rawVis[0].Silent || !foldedVis[0].Silent {
			rt.Fatalf("clean background round hazard=%s opening=%s must classify silent: raw=%+v folded=%+v", hazard, openingKind, rawVis[0], foldedVis[0])
		}
	})
}
