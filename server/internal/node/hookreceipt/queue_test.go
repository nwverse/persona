package hookreceipt

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestConsecutivePermissionResults(t *testing.T) {
	var q Queue
	save := func(id, key string) {
		ix := proto.Interaction{SessionID: "s", ID: id, CanAttachReceipt: true}
		r := proto.Resolution{AnsweredBy: proto.AnsweredByAssistant, AttachReceipt: true, ReceiptMessage: "Bash " + id}
		q.Save(ix, r, "s/Bash", key)
	}
	save("first", "one")
	save("second", "two")
	save("second", "two")
	if q.Result("PostToolUse", "other/Bash", "", "two") != nil {
		t.Fatal("wrong session")
	}
	for _, tc := range []struct{ event, key, want string }{{"PostToolUse", "two", "Bash second"}, {"PostToolUseFailure", "one", "Bash first"}} {
		out := q.Result(tc.event, "s/Bash", "", tc.key)
		result := out.(map[string]any)["hookSpecificOutput"].(map[string]any)
		if result["hookEventName"] != tc.event || result["additionalContext"] != tc.want {
			t.Fatalf("misattributed result: %v", out)
		}
		if q.Result(tc.event, "s/Bash", "", tc.key) != nil {
			t.Fatal("duplicate receipt")
		}
	}
	save("third", "one")
	q.End("s")
	if q.Result("PostToolUse", "s/Bash", "", "one") != nil {
		t.Fatal("receipt crossed turn")
	}
}

func TestNegotiatedQuestionResult(t *testing.T) {
	var q Queue
	ix := proto.Interaction{SessionID: "s", ID: "card", ToolUseID: "call", CanAttachReceipt: true}
	r := proto.Resolution{AnsweredBy: proto.AnsweredByAssistant, ReceiptMessage: "Delegated answer"}
	q.Save(ix, r, "s/ask", "original")
	if q.Result("PostToolUse", "s/ask", "call", "original") != nil {
		t.Fatal("legacy manager already steers")
	}
	r.AttachReceipt = true
	q.Save(ix, r, "s/ask", "original")
	if q.Result("PostToolUse", "s/ask", "other", "original") != nil || q.Result("PostToolUse", "s/ask", "call", "changed") == nil {
		t.Fatal("question result did not follow its call ID")
	}
}
