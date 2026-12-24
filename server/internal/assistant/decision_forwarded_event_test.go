//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// A Persona-authored message that has no message-source block on the wire yet (an older
// manager, a queued retry, a wait wake) still must not read as the owner's answer to a pending
// decision. The envelope and the wait-until wake are the two texts that reached a tasked Agent
// in production.
func TestAutomatedAgentInputTextsAreNotOwnerReplies(t *testing.T) {
	envelope := inboxcontext.ForwardEnvelope("github", "gh:1", "reviewer", "CI failed", "Please re-check.",
		"todo_1", "https://example/repo/pull/1", "pull_request")
	wake := "[Persona wait_until — automated hub notification, not a user instruction]\n" +
		"The wait on PR 1 ended (deploy_skipped). Continue the task."
	prEvent := prEventNotice + "\nTask: T (todo_1)\nEvent: ci_failure\nPR: https://example/repo/pull/1\n"
	// Older deploy_skipped wakes shipped localized without the English header.
	deployWakeEN := "Local deployment skipped the commit you were waiting for. Verify the reason, then use a regular merge on your own branch to resolve any conflicts before waiting for the new commit.\n\ncommit abc1234"
	deployWakeZH := "本机部署跳过了你在等的提交。先核对原因，有冲突就用普通 merge 在自己的分支解决，再等待新提交部署。\n\ncommit abc1234"
	deployWakeJA := "待機していたコミットがローカルデプロイでスキップされました。理由を確認し、競合があれば自分のブランチで通常のマージを使って解消してから、新しいコミットのデプロイを待ってください。\n\ncommit abc1234"

	for _, tc := range []struct {
		name, text string
	}{
		{"inbox forward envelope", envelope},
		{"wait-until wake", wake},
		{"pr event notice", prEvent},
		{"deploy wake en", deployWakeEN},
		{"deploy wake zh", deployWakeZH},
		{"deploy wake ja", deployWakeJA},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if prompts.UserAuthoredContext(tc.text) {
				t.Fatal("raw automated text must not carry the owner sentinel")
			}
			if taskapp.OwnerAuthoredDecisionText(tc.text) {
				t.Fatalf("automated input was treated as owner text: %.80q", tc.text)
			}
		})
	}

	// The stable wait-until client_msg_id binds a localized wake even when its wording changes.
	idBound := prompts.ItemSource(proto.Item{
		Role: "user", Kind: proto.KindText, Text: deployWakeZH, ClientMsgID: "wait-until:0123456789abcdef",
	})
	if idBound == nil || idBound.Kind != proto.SourceNotice {
		t.Fatalf("wait-until client_msg_id did not bind the wake source: %+v", idBound)
	}

	// The same text pasted by the owner's own app is protected with the author=user sentinel
	// before it reaches the manager: it stays the owner's words.
	protected := prompts.ProtectUserMessage(envelope)
	if !prompts.UserAuthoredContext(protected) || !taskapp.OwnerAuthoredDecisionText(protected) {
		t.Fatal("a protected owner paste must still count as owner-authored")
	}
}

// The hook path: an older node reports prompt_source=user for an automatically forwarded event,
// and the transcript backstop must recognize the envelope instead of failing open.
func TestForwardedInboxEventHookDoesNotPauseDecision(t *testing.T) {
	s, f, todo := decisionAgentReplyService(t)
	a := askOf(s, todo.ID)
	now := time.Now()
	envelope := inboxcontext.ForwardEnvelope("github", "gh:2", "reviewer", "Review", "Please look.",
		todo.ID, "https://example/repo/pull/2", "pull_request")
	f.items = []proto.Item{
		{Seq: 1, Role: "user", Kind: proto.KindText, TS: now.Add(-time.Second), Text: envelope},
		{Seq: 2, Role: "assistant", Kind: proto.KindText, TS: now, Text: "On it."},
	}
	params, _ := json.Marshal(map[string]any{
		"session_id": a.SessionID, "event": "UserPromptSubmit", "prompt_source": "user",
	})
	if !s.NodeEvent(a.MachineID, "hook.event", params) {
		t.Fatal("hook event was not accepted")
	}
	waitFleetOrder(t, s)
	if got := askOf(s, todo.ID); got == nil || got.AgentReply != nil || !got.DueAt.IsZero() {
		t.Fatalf("forwarded inbox event paused the pending decision: %+v", got)
	}
	if signalled(s, f, todo.ID, sigDecisionReply, "task_decided") {
		t.Fatal("forwarded inbox event emitted a decision_reply signal")
	}
}

// The hub authenticates the owner's own app before SendParams wraps a quoted template with the
// author=user sentinel, and the user_spoke event arrives before that wrapping. Such an attested
// send must still pause the default even when its text is a forwarded-event envelope: the sender
// identity, not the marker, decides ownership.
func TestAttestedOwnerPasteOfForwardedEnvelopeStillCounts(t *testing.T) {
	s, _, todo := decisionAgentReplyService(t)
	a := askOf(s, todo.ID)
	envelope := inboxcontext.ForwardEnvelope("github", "gh:5", "reviewer", "Review", "Please look.",
		todo.ID, "https://example/repo/pull/6", "pull_request")
	ctx := withOwnerAttestedInput(context.Background())
	s.UserSpokeMessage(ctx, SessionRef{MachineID: a.MachineID, SessionID: a.SessionID}, envelope, "app-msg-1", true)
	waitFor(t, "the attested owner paste to pause the default", func() bool {
		got := askOf(s, todo.ID)
		return got != nil && got.AgentReply != nil && !got.DueAt.IsZero()
	})
	if got := askOf(s, todo.ID); got.Chosen != "" {
		t.Fatalf("pasted envelope must not settle an option: %+v", got)
	}
}

// The user_spoke text path (hub forwarded text, older hub without sender classification) must
// reject the automated envelope as well.
func TestForwardedInboxEventSpokeTextDoesNotPauseDecision(t *testing.T) {
	s, f, todo := decisionAgentReplyService(t)
	a := askOf(s, todo.ID)
	envelope := inboxcontext.ForwardEnvelope("github", "gh:3", "reviewer", "Review", "Please look.",
		todo.ID, "https://example/repo/pull/3", "pull_request")
	s.userSpokeText(context.Background(), SessionRef{MachineID: a.MachineID, SessionID: a.SessionID}, envelope)
	if got := askOf(s, todo.ID); got == nil || got.AgentReply != nil || !got.DueAt.IsZero() {
		t.Fatalf("forwarded inbox text paused the pending decision: %+v", got)
	}
	if signalled(s, f, todo.ID, sigDecisionReply, "task_decided") {
		t.Fatal("forwarded inbox text emitted a decision_reply signal")
	}
}

// The turn-end path is what withdrew the card in production: the wait wake / forwarded event
// is the latest user input and the Agent ends with a closeout, so decisionReplyTurnEnded used to
// record it as a handled owner reply.
func TestForwardedEventTurnEndDoesNotWithdrawDecision(t *testing.T) {
	s, f, todo := decisionAgentReplyService(t)
	a := askOf(s, todo.ID)
	asked := a.AskedAt
	envelope := inboxcontext.ForwardEnvelope("assistant", "assistant:skip", "deployment", "Deploy skipped",
		"the local hub skipped this commit", todo.ID, "https://example/repo/pull/4", "pull_request")
	f.items = []proto.Item{
		{Seq: 1, ID: "question#0", Role: "assistant", Kind: proto.KindText, TS: asked.Add(time.Second),
			Text: "Should we wait for the deployment?"},
		{Seq: 2, ID: "event#0", Role: "user", Kind: proto.KindText, TS: asked.Add(2 * time.Second), Text: envelope},
	}
	answer := "Deployment skipped; continuing.\n<closeout status=\"done\" merged=\"yes\" deployed=\"no\">\ndid: continue\n</closeout>"
	last := proto.Session{MachineID: a.MachineID, SessionID: a.SessionID}
	if s.decisionReplyTurnEnded(context.Background(), todoNow(s, todo.ID), last, f.items, answer) {
		t.Fatal("an automated forwarded event was recorded as a handled owner reply")
	}
	if got := askOf(s, todo.ID); got == nil || got.AgentReply != nil {
		t.Fatalf("the decision card was withdrawn by a forwarded event: %+v", got)
	}
	if signalled(s, f, todo.ID, sigDecisionReply, "task_decided") {
		t.Fatal("a forwarded event emitted a decision_reply signal")
	}
}

// A real owner reply after the automated event still follows the original rules.
func TestOwnerReplyAfterForwardedEventStillHandled(t *testing.T) {
	s, f, todo := decisionAgentReplyService(t)
	a := askOf(s, todo.ID)
	asked := a.AskedAt
	envelope := inboxcontext.ForwardEnvelope("github", "gh:4", "reviewer", "Review", "Please look.",
		todo.ID, "https://example/repo/pull/5", "pull_request")
	ownerReply := "我倾向先小范围灰度，明天再全量"
	f.items = []proto.Item{
		{Seq: 1, ID: "event#0", Role: "user", Kind: proto.KindText, TS: asked.Add(time.Second), Text: envelope},
		{Seq: 2, ID: "owner#0", Role: "user", Kind: proto.KindText, TS: asked.Add(2 * time.Second), Text: ownerReply},
	}
	answer := "Recorded.\n<closeout status=\"done\" merged=\"yes\" deployed=\"yes\">\ndid: answer\n</closeout>"
	last := proto.Session{MachineID: a.MachineID, SessionID: a.SessionID}
	if !s.decisionReplyTurnEnded(context.Background(), todoNow(s, todo.ID), last, f.items, answer) {
		t.Fatal("a genuine owner reply after the forward was not handled")
	}
	if got := askOf(s, todo.ID); got == nil || got.AgentReply == nil ||
		!strings.Contains(got.AgentReply.Text, ownerReply) {
		t.Fatalf("owner reply was not recorded: %+v", got)
	}
}
