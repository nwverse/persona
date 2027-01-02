package codexhooks

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestSettledToolRejectsLateQuestionAndPrompt(t *testing.T) {
	var book Book
	event := Report{Event: EventPostTool, TurnID: "turn", ToolUseID: "tool", At: time.Now()}
	book.Record("session", "original", event, false, false)
	event.At = event.At.Add(time.Second)
	for _, late := range []string{EventPreTool, EventPrompt} {
		event.Event = late
		book.Record("session", "stale", event, false, false)
		if got := book.Get("session"); got.Status != proto.StatusWorking || got.Event != EventPostTool || got.Pane != "original" {
			t.Fatalf("late %s replaced the settled tool or its pane: %+v", late, got)
		}
	}
}
