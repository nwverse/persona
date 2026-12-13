package node

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func decisionMessage(t *testing.T, out any) string {
	t.Helper()
	return out.(map[string]any)["hookSpecificOutput"].(map[string]any)["decision"].(map[string]any)["message"].(string)
}

// Current managers supply a complete receipt. Only legacy replies use the phone prefix.
func TestPlanDenialUsesHubActorReceipt(t *testing.T) {
	for _, tc := range []struct{ actor, receipt, feedback string }{
		{"", "Read-only policy denied the plan.", "Stay in plan mode."},
		{proto.AnsweredByAssistant, "Supervisor declined the plan.", "Use JSON."},
		{"", "", "add tests first"},
	} {
		n := codexTestNode(t)
		fh := withFakeHub(t, n)
		fh.answer = func(ix proto.Interaction) proto.Resolution {
			if ix.Kind != proto.IxPlan || ix.ToolName != "ExitPlanMode" {
				t.Errorf("plan exit interaction = %+v", ix)
			}
			return proto.Resolution{Approve: new(false), AnsweredBy: tc.actor, Feedback: tc.feedback, ReceiptMessage: tc.receipt}
		}
		out, _ := runPermissionHook(t, n, hookInput{HookEventName: "PermissionRequest", SessionID: decidedSession, PermissionMode: "plan", ToolName: "ExitPlanMode", ToolInput: json.RawMessage(`{"plan":"Check"}`)})
		msg := decisionMessage(t, out)
		if tc.receipt != "" && msg != tc.receipt || tc.receipt == "" && (!strings.Contains(msg, "用户在手机上打回了这个计划") || !strings.Contains(msg, "修改意见：add tests first")) {
			t.Fatalf("unexpected denial for %+v: %q", tc, msg)
		}
	}
}

func TestDelegatedResultContext(t *testing.T) {
	n := codexTestNode(t)
	fh := withFakeHub(t, n)
	fh.answer = func(ix proto.Interaction) proto.Resolution {
		if !ix.CanAttachReceipt {
			t.Error("missing result capability")
		}
		return proto.Resolution{AttachReceipt: true, AnsweredBy: proto.AnsweredByAssistant, ReceiptMessage: ix.ToolName, Approve: new(true), Allow: new(true), Answers: map[string]string{"Which?": "A"}}
	}
	for tool, input := range map[string]string{"ExitPlanMode": `{"plan":"Check"}`, "Bash": `{"command":"echo ok"}`, "AskUserQuestion": `{"questions":[{"question":"Which?"}]}`} {
		for _, event := range []string{"PermissionRequest", "PostToolUse"} {
			raw, _ := json.Marshal(hookInput{SessionID: decidedSession, HookEventName: event, ToolName: tool, ToolInput: json.RawMessage(input)})
			out, err := n.handleHook(t.Context(), sockRequest{Input: raw, ResultContext: true, Attempt: tool})
			if err != nil || out == nil {
				t.Fatalf("%s %s: %v %v", tool, event, out, err)
			}
			result := out.(map[string]any)["hookSpecificOutput"].(map[string]any)
			if event == "PostToolUse" && result["additionalContext"] != tool {
				t.Fatalf("wrong receipt: %v", out)
			}
		}
	}
}
