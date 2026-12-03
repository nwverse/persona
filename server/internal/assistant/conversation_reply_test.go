package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestConversationReplyQuestion(t *testing.T) {
	for _, tc := range []struct {
		text string
		want bool
	}{
		{"!42 要不要上线，回『上线』我就按顺序做", true},
		{"Would you like me to publish the update?", true},
		{"Shall I proceed?", true},
		{"# Decision\nShall I proceed?", true},
		{"**Decision**\nShall I proceed?", true},
		{"Would you like me to **publish**?", true},
		{"続けましょうか？", true},
		{"> Shall I proceed?", false},
		{"```text\nShall I proceed?\n```", false},
		{"~~~\n要不要上线\n~~~", false},
		{"Example: `Shall I proceed?`", false},
		{"The previous message said “Shall I proceed?”", false},
		{"引用：「要不要上线？」", false},
		{"    Shall I proceed?", false},
		{"难道你要不要上线还不清楚吗？", false},
		{"Wouldn't it be odd to ask shall I proceed?", false},
		{"The update is deployed.", false},
		{"Why would you like me to publish this?", false},
	} {
		t.Run(tc.text, func(t *testing.T) {
			if got := conversationReplyQuestion(tc.text); (got != "") != tc.want {
				t.Fatalf("question=%q, want present=%v", got, tc.want)
			}
		})
	}
}

func conversationReplyRig(t *testing.T, extra ...proto.Item) (*Service, *fakeHub) {
	t.Helper()
	s, f := workService(t)
	c := stopped("lead", "Shall I publish the update?")
	c.Assistant, c.UpdatedAt = true, time.Now().UTC()
	f.sessions["box"] = []proto.Session{c}
	f.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) {
		items := []proto.Item{{Role: "user", Kind: proto.KindText, Text: "Check the update."}}
		items = append(items, extra...)
		items = append(items, proto.Item{Role: "assistant", Kind: proto.KindText, Text: c.LastText})
		return map[string]any{"items": items}, nil
	})
	return s, f
}

func assertNoConversationReplyWork(t *testing.T, s *Service) {
	t.Helper()
	if cards := s.workCards(); len(cards) != 0 {
		t.Fatalf("unexpected cards: %+v", cards)
	}
	if asks := s.pendingQuestions(); len(asks) != 0 {
		t.Fatalf("unexpected questions: %+v", asks)
	}
	snap := s.snapshot(context.Background())
	if len(snap.Interactions) != 0 {
		t.Fatalf("snapshot interactions: %+v", snap.Interactions)
	}
	if report := s.workReport(context.Background()); len(report.Sessions) != 0 {
		t.Fatalf("pending work: %+v", report.Sessions)
	}
}

func TestConversationReplyReminderOnly(t *testing.T) {
	_, f := conversationReplyRig(t)
	st := &workMemStore{}
	s := newServiceOn(t, f, st)
	ctx := context.Background()
	s.conversationReplySettled(ctx, "box", "lead")
	s.conversationReplySettled(ctx, "box", "lead")
	assertNoConversationReplyWork(t, s)
	st.wmu.Lock()
	persisted := len(st.rows)
	st.wmu.Unlock()
	if persisted != 0 {
		t.Fatalf("prose created %d persisted work entries", persisted)
	}
	// A native new message must not erase guidance before the next context is assembled.
	s.UserSpoke(ctx, SessionRef{MachineID: "box", SessionID: "lead"})
	s.TurnStarted(ctx, SessionRef{MachineID: "box", SessionID: "lead"})
	out := s.contextResult(ctx, ContextParams{MachineID: "box", SessionID: "lead"}, "Live snapshot", "", true)
	if !strings.Contains(out.Text, prompts.RenderConversationReplyReminder(string(s.lang(ctx)))) || !strings.Contains(out.Text, "ask_user") {
		t.Fatalf("next live context has no reminder: %s", out.Text)
	}
	assertNoConversationReplyWork(t, s)
	if got := f.pushed(); len(got) != 0 {
		t.Fatalf("prose reminder pushed to user: %v", got)
	}
	if got := f.sentToAgents(); len(got) != 0 {
		t.Fatalf("reminder woke an agent: %v", got)
	}
}

func TestConversationReplyStructuredCardSuppressesReminder(t *testing.T) {
	for _, name := range []string{"ask_user", "task_review"} {
		for _, failed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/failed=%v", name, failed), func(t *testing.T) {
				s, _ := conversationReplyRig(t,
					proto.Item{Kind: "tool_use", ToolName: name, ToolUseID: "call", ToolInput: json.RawMessage(`{"verdict":"needs_user"}`)},
					proto.Item{Kind: "tool_result", ToolUseID: "call", IsError: failed})
				s.conversationReplySettled(context.Background(), "box", "lead")
				assertNoConversationReplyWork(t, s)
				if got := s.conversationReplyReminder("box", "lead", "en"); (got != "") != failed {
					t.Fatalf("reminder=%q failed=%v", got, failed)
				}
			})
		}
	}
}

func TestConversationReplyTurnEnded(t *testing.T) {
	s, _ := conversationReplyRig(t)
	s.TurnEnded(context.Background(), SessionRef{MachineID: "box", SessionID: "lead"})
	waitFor(t, "optional prose reminder", func() bool { return s.conversationReplyReminder("box", "lead", "en") != "" })
	assertNoConversationReplyWork(t, s)
}

func TestConversationReplyHeadingsDoNotRemind(t *testing.T) {
	for _, text := range []string{"# Shall I proceed?", "## 要不要上线", "**根上要不要修**", "__Shall I proceed?__"} {
		t.Run(text, func(t *testing.T) {
			s, f := conversationReplyRig(t)
			f.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) {
				return map[string]any{"items": []proto.Item{{Role: "assistant", Kind: proto.KindText, Text: text}}}, nil
			})
			s.conversationReplySettled(context.Background(), "box", "lead")
			if got := s.conversationReplyReminder("box", "lead", "en"); got != "" {
				t.Fatalf("heading triggered reminder: %s", got)
			}
			assertNoConversationReplyWork(t, s)
		})
	}
}

func TestConversationReplyNextSettledAnswerClearsReminder(t *testing.T) {
	s, f := conversationReplyRig(t)
	ctx := context.Background()
	s.conversationReplySettled(ctx, "box", "lead")
	f.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) {
		return map[string]any{"items": []proto.Item{{Role: "assistant", Kind: proto.KindText, Text: "The update remains local."}}}, nil
	})
	s.conversationReplySettled(ctx, "box", "lead")
	if got := s.conversationReplyReminder("box", "lead", "en"); got != "" {
		t.Fatalf("obsolete reminder: %s", got)
	}
}

func TestConversationReplyLegacyCardsRetiredAfterUpgrade(t *testing.T) {
	for _, alreadyUp := range []bool{false, true} {
		t.Run(fmt.Sprintf("hub_card=%v", alreadyUp), func(t *testing.T) {
			_, f := conversationReplyRig(t)
			ctx := context.Background()
			st := &workMemStore{}
			now := time.Now().UTC()
			w := proto.WorkState{By: conversationReplyBy, Phase: proto.WorkBlocked, On: proto.WaitUser, TurnAt: now, InteractionID: "legacy-prose", Questions: []proto.Question{{Question: "Shall I proceed?"}}}
			e := db.SessionWork{MachineID: "box", SessionID: "lead", TurnAt: now, UpdatedAt: now, InteractionID: w.InteractionID, Work: w}
			if err := st.PutSessionWork(ctx, e); err != nil {
				t.Fatal(err)
			}
			if alreadyUp {
				f.mu.Lock()
				f.hubCards = []proto.Interaction{workCard("box", stopped("lead", ""), w, e.InteractionID)}
				f.mu.Unlock()
			}
			s := newServiceOn(t, f, st)
			if !s.loadWork(ctx) {
				t.Fatal("load failed")
			}
			assertNoConversationReplyWork(t, s)
			restored := entryOf(t, s, "lead")
			if restored.InteractionID != "" || restored.Work.Phase != "" || restored.WakeAt != nil {
				t.Fatalf("legacy pending state retained: %+v", restored)
			}
			if ix, keep := s.cardBack(s.newWorkView(ctx), e, now); ix != nil || keep {
				t.Fatalf("legacy card can return: %+v %v", ix, keep)
			}
			restarted := newServiceOn(t, f, st)
			if !restarted.loadWork(ctx) {
				t.Fatal("reload failed")
			}
			assertNoConversationReplyWork(t, restarted)
		})
	}
}

func TestConversationReplyExplicitReplacementStillWorks(t *testing.T) {
	s, _ := conversationReplyRig(t)
	ctx := context.Background()
	s.conversationReplySettled(ctx, "box", "lead")
	_, err := s.toolAskUser(ctx, "box", "lead", json.RawMessage(`{"questions":[{"question":"Publish the update?"}],"why_owner":"irreversible","wait":false}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.pendingQuestions()) != 1 {
		t.Fatal("explicit question missing")
	}
	if got := s.conversationReplyReminder("box", "lead", "en"); got != "" {
		t.Fatalf("structured replacement retained reminder: %s", got)
	}
	if len(s.workCards()) != 0 {
		t.Fatal("explicit ask generated inferred work")
	}
}

func TestGoldenConversationReplyReminder(t *testing.T) {
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		golden(t, "conversation_reply."+lang, prompts.RenderConversationReplyReminder(lang))
	}
}
