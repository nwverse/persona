package transcript

import (
	"crypto/sha256"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func resumeOwnerItems() []proto.Item {
	return []proto.Item{{ID: "u1#0", Seq: 10, Role: "user", Kind: proto.KindText,
		Text: "search the knowledge base", ClientMsgID: "owner-1"}}
}

func resumeToolBatch(items []proto.Item, names ...string) []proto.Item {
	for i, name := range names {
		id := "tool-" + name
		items = append(items,
			proto.Item{ID: "a" + id + "#0", Seq: 11 + 2*i, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: id, ToolName: name},
			proto.Item{ID: "u" + id + "#0", Seq: 12 + 2*i, Role: "user", Kind: proto.KindToolResult, ToolUseID: id, Text: "result"},
		)
	}
	return items
}

func TestAssessTurnResumePureModelRequest(t *testing.T) {
	items := resumeOwnerItems()
	boundary, reason := AssessTurnResume(items, false, "owner-1")
	if reason != TurnResumeEligible || boundary.ToolCalls() != 0 || boundary.LastSeq() != 10 {
		t.Fatalf("pure model interruption: reason=%q boundary=%+v", reason, boundary)
	}
}

func TestAssessTurnResumeCompleteReadOnlyBatch(t *testing.T) {
	items := resumeToolBatch(resumeOwnerItems(), "mcp__persona__kb_search", "Read")
	boundary, reason := AssessTurnResume(items, false, "owner-1")
	if reason != TurnResumeEligible || boundary.ToolCalls() != 2 || !boundary.ReadOnly() {
		t.Fatalf("complete read-only batch: reason=%q boundary=%+v", reason, boundary)
	}
}

func TestAssessTurnResumeDanglingTool(t *testing.T) {
	items := resumeToolBatch(resumeOwnerItems(), "kb_search")
	items = items[:len(items)-1]
	if _, reason := AssessTurnResume(items, false, "owner-1"); reason != TurnResumeDanglingTool {
		t.Fatalf("dangling tool reason = %q", reason)
	}
}

func TestAssessTurnResumeUnknownAndWriteToolsNeedManual(t *testing.T) {
	for _, name := range []string{"Bash", "Write", "mcp__other__kb_search", "mcp__persona__kb_update"} {
		t.Run(name, func(t *testing.T) {
			items := resumeToolBatch(resumeOwnerItems(), name)
			if _, reason := AssessTurnResume(items, false, "owner-1"); reason != TurnResumeUnsafeTool {
				t.Fatalf("unsafe tool %s reason = %q", name, reason)
			}
		})
	}
}

func TestAssessTurnResumeNewInputAndStop(t *testing.T) {
	newer := resumeToolBatch(resumeOwnerItems(), "kb_search")
	newer = append(newer, proto.Item{ID: "u2#0", Seq: 20, Role: "user", Kind: proto.KindText, Text: "never mind", ClientMsgID: "owner-2"})
	if _, reason := AssessTurnResume(newer, false, "owner-1"); reason != TurnResumeNewInput {
		t.Fatalf("new input reason = %q", reason)
	}
	stopped := append(resumeOwnerItems(), proto.Item{ID: "n#0", Seq: 11, Kind: proto.KindNotice, Text: InterruptedNotice})
	if _, reason := AssessTurnResume(stopped, false, "owner-1"); reason != TurnResumeStopped {
		t.Fatalf("stop reason = %q", reason)
	}
	apiInterrupted := resumeToolBatch(resumeOwnerItems(), "mcp__persona__kb_search")
	apiInterrupted = append(apiInterrupted, proto.Item{ID: "api#0", Seq: 20, Kind: proto.KindNotice,
		Text: "API error: intentional interrupted model request (retrying)"})
	if _, reason := AssessTurnResume(apiInterrupted, false, "owner-1"); reason != TurnResumeEligible {
		t.Fatalf("API interruption reason = %q, want eligible", reason)
	}
}

func TestAssessTurnResumeAlreadyAnswered(t *testing.T) {
	items := append(resumeOwnerItems(), proto.Item{ID: "a1#0", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "Here is the answer."})
	if _, reason := AssessTurnResume(items, false, "owner-1"); reason != TurnResumeAlreadyAnswered {
		t.Fatalf("answered reason = %q", reason)
	}
}

func TestAssessTurnResumeOwnerTextHashAfterRestart(t *testing.T) {
	items := resumeOwnerItems()
	items[0].ClientMsgID = ""
	digest := sha256.Sum256([]byte(items[0].Text))
	if _, reason := AssessTurnResume(items, false, "owner-1", digest[:]); reason != TurnResumeEligible {
		t.Fatalf("hash-verified owner reason = %q", reason)
	}
	wrong := sha256.Sum256([]byte("different"))
	if _, reason := AssessTurnResume(items, false, "owner-1", wrong[:]); reason != TurnResumeNoOwner {
		t.Fatalf("wrong hash reason = %q", reason)
	}
}

func TestAssessTurnResumeSettledAcceptsOneContinuationThenAnswer(t *testing.T) {
	items := resumeToolBatch(resumeOwnerItems(), "mcp__persona__kb_search")
	checkpoint := items[len(items)-1].Seq
	prompt := prompts.RenderAssistantAnswerAgain(prompts.AssistantAnswerAgain{Language: "English"})
	if prompts.ParseInjected(prompt) == nil {
		t.Fatal("test prompt is not recognized as an injected answer_again")
	}
	items = append(items,
		proto.Item{ID: "prompt#0", Seq: checkpoint + 1, Role: "user", Kind: proto.KindText, Text: prompt},
		proto.Item{ID: "answer#0", Seq: checkpoint + 2, Role: "assistant", Kind: proto.KindText, Text: "Final answer."},
	)
	boundary, reason := AssessTurnResumeSettled(items, "owner-1", checkpoint, nil)
	if reason != TurnResumeAlreadyAnswered || !boundary.HasFinalAnswer() {
		t.Fatalf("settled continuation: reason=%q boundary=%+v", reason, boundary)
	}
}
