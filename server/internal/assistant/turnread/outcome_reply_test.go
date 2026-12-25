package turnread_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/proto"
)

// leadInTurn is a turn that ends on a line that only leads into the tool calls after it, with no text after them.
func leadInTurn(before ...proto.Item) []proto.Item {
	items := append([]proto.Item{{Kind: proto.KindText, Role: "user", Text: "Clear the scratch directory."}}, before...)
	return append(items,
		proto.Item{Kind: proto.KindText, Role: "assistant", Text: "Let me check what's left in it before deleting it:"},
		proto.Item{Kind: proto.KindToolUse, Role: "assistant", ToolName: "Bash", Text: "ls /tmp/scratch"},
		proto.Item{Kind: proto.KindToolResult, Role: "user", Text: "a.txt"})
}

// A text followed only by the tool calls it introduces is no reply; an earlier text of the turn that is not one still is,
// and so is a last text no tool call follows, colon or not.
func TestOutcomeReplySkipsLeadIn(t *testing.T) {
	if reply, leadIn := turnread.OutcomeReply(leadInTurn()); reply != "" || !leadIn {
		t.Fatalf("lead-in only = %q, %v; want none", reply, leadIn)
	}
	report := "Done: PR https://github.com/o/r/pull/7 merged, the live check passed.\n\nNothing else is open."
	if reply, leadIn := turnread.OutcomeReply(leadInTurn(proto.Item{Kind: proto.KindText, Role: "assistant", Text: report},
		proto.Item{Kind: proto.KindToolUse, Role: "assistant", ToolName: "Bash"})); reply != report || !leadIn {
		t.Fatalf("report before the lead-in = %q, %v", reply, leadIn)
	}
	for _, text := range []string{"Here is what changed:", "修好了，PR 已合并。"} {
		items := []proto.Item{{Kind: proto.KindToolUse, Role: "assistant"}, {Kind: proto.KindText, Role: "assistant", Text: text}}
		if reply, leadIn := turnread.OutcomeReply(items); reply != text || leadIn {
			t.Fatalf("last text %q = %q, %v", text, reply, leadIn)
		}
	}
	// "：" and "…" lead in as ":" does; a sentence that ends otherwise followed by a tool call is still the reply.
	for text, want := range map[string]bool{"我先看看还剩什么：": true, "Checking the logs…": true, "**Next:**": true, "All done.": false} {
		items := []proto.Item{{Kind: proto.KindText, Role: "assistant", Text: text}, {Kind: proto.KindToolUse, Role: "assistant"}}
		if reply, leadIn := turnread.OutcomeReply(items); leadIn != want || (reply == "") != want {
			t.Fatalf("%q = %q, %v; want lead-in %v", text, reply, leadIn, want)
		}
	}
}
