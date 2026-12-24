package integration_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// supervisorSendText renders the transcript line the manager's own send paths persist:
// a plain agent_send / interrupt instruction carries a conversation source block; a side
// conversation additionally carries the side-conversation envelope (tools.go).
func supervisorSendText(kind string) string {
	text := "Please also check the failing tests."
	switch kind {
	case "side":
		return prompts.MessageSourceText(
			prompts.RenderSideConversation(text),
			prompts.SentSource("conv1", text),
		)
	default:
		return prompts.MessageSourceText(text, prompts.SentSource("conv1", text))
	}
}

// Every message a supervisor conversation sends the tasked Agent is another conversation's
// words, never the owner answering the card: the hook path must leave the default running.
func TestSupervisorSendHookDoesNotPauseDecision(t *testing.T) {
	for _, kind := range []string{"agent_send", "side", "interrupt"} {
		t.Run(kind, func(t *testing.T) {
			e := newDecisionEnv(t)
			now := time.Now().UTC()
			e.hub.setItems(e.session,
				proto.Item{Seq: 1, Role: "assistant", Kind: proto.KindText, TS: e.askedAt.Add(time.Second), Text: "Choose next step?"},
				proto.Item{Seq: 2, Role: "user", Kind: proto.KindText, TS: e.askedAt.Add(2 * time.Second), Text: supervisorSendText(kind)},
			)
			raw, _ := json.Marshal(map[string]any{"session_id": e.session, "event": "UserPromptSubmit", "prompt_source": "user"})
			if !e.svc.NodeEvent("box", "hook.event", raw) {
				t.Fatal("hook event rejected")
			}
			waitSettleUntil(t, "hook decision check", 5*time.Second, func() bool {
				return e.ledger(t).AgentReply == nil
			})
			// A genuine owner prompt after the manager's message still pauses: the gate ran.
			e.hub.setItems(e.session,
				proto.Item{Seq: 1, Role: "assistant", Kind: proto.KindText, TS: e.askedAt.Add(time.Second), Text: "Choose next step?"},
				proto.Item{Seq: 2, Role: "user", Kind: proto.KindText, TS: e.askedAt.Add(2 * time.Second), Text: supervisorSendText(kind)},
				proto.Item{Seq: 3, Role: "user", Kind: proto.KindText, TS: now.Add(time.Second), Text: "先按 Repair 来"},
			)
			raw2, _ := json.Marshal(map[string]any{"session_id": e.session, "event": "UserPromptSubmit", "prompt_source": "user"})
			e.svc.NodeEvent("box", "hook.event", raw2)
			e.waitPaused(t, true)
		})
	}
}

// The turn-end path excludes the same manager-sent input from UserInputPositions, so the
// Agent's closeout after it must not mark the decision handled.
func TestSupervisorSendTurnEndDoesNotWithdrawDecision(t *testing.T) {
	for _, kind := range []string{"agent_send", "side", "interrupt"} {
		t.Run(kind, func(t *testing.T) {
			e := newDecisionEnv(t)
			now := time.Now().UTC()
			e.hub.setSessions("box", proto.Session{
				SessionID: e.session, MachineID: "box", Agent: "claude", Launcher: "claude",
				Cwd: "/code/app", Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: now,
			})
			answer := "Continuing after the supervisor message.\n<closeout status=\"done\" merged=\"yes\" deployed=\"no\">\ndid: continue\n</closeout>"
			e.svc.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: e.session})
			e.hub.setItems(e.session,
				proto.Item{ID: "q", Role: "assistant", Kind: proto.KindText, TS: e.askedAt.Add(time.Second), Text: "Choose next step?"},
				proto.Item{ID: "m", Role: "user", Kind: proto.KindText, TS: e.askedAt.Add(2 * time.Second), Text: supervisorSendText(kind)},
				proto.Item{ID: "a", Role: "assistant", Kind: proto.KindText, TS: now, Text: answer},
				proto.Item{Kind: "turn_duration", TS: now},
			)
			e.svc.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: e.session})
			waitSettleUntil(t, "turn settle", 5*time.Second, func() bool { return e.ledger(t).AgentReply == nil })
		})
	}
}
