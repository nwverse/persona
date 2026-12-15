package convswitch

import (
	"github.com/nwverse/persona/server/internal/assistantwire"
	"strings"
	"testing"
)

func TestChatSwitchReceipts(t *testing.T) {
	if chatOperationID("message") != "fb_sw_message" {
		t.Fatal("unexpected operation id")
	}
	prefix := strings.Repeat("a", 130)
	if a, b := chatOperationID(prefix+"1"), chatOperationID(prefix+"2"); len(a) > 128 || a == b || a != chatOperationID(prefix+"1") {
		t.Fatal(a, b)
	}
	for _, outcome := range []string{Switched, Switching, Queued, Refused} {
		r := chatResult(ConversationSwitchItem{Outcome: outcome, Reason: "internal"})
		if string(r.Outcome) != outcome || r.Outcome == assistantwire.ChatRefused && (r.ReasonKey == "" || r.ReasonKey == "internal") {
			t.Fatal(r)
		}
	}
}
