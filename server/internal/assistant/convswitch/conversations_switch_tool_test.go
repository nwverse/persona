package convswitch

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestConversationSwitchFreshSegmentToolSchema(t *testing.T) {
	for _, language := range []string{"", "en", "zh-Hans", "ja"} {
		tool := prompts.Tool("conversations_switch", language)
		if !strings.Contains(tool.Description, "`fresh_segment` queues") || !strings.Contains(tool.Description, "end this turn") {
			t.Errorf("language %q lacks guidance for a queued self-switch: %s", language, tool.Description)
		}
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatal(err)
		}
		if _, ok := schema.Properties["fresh_segment"]; !ok {
			t.Errorf("language %q does not expose fresh_segment: %s", language, tool.InputSchema)
		}
	}
}

func TestFreshSegmentRechecksTheTurnBeforeHandoff(t *testing.T) {
	c := New(fakeHost{})
	item := ConversationSwitchItem{FreshSegment: true, Outcome: Queued}
	row := proto.Session{Status: proto.StatusWorking, State: proto.StateWorking}
	if got := c.readiness(&item, row); got != Queued {
		t.Fatalf("running turn: %s", got)
	}
	row.State = proto.StateNeedsYou
	if got := c.readiness(&item, row); got != Refused {
		t.Fatalf("approval during turn: %s", got)
	}
	row.Status, row.State = proto.StatusOffline, proto.StateOffline
	if got := c.readiness(&item, row); got != Refused {
		t.Fatalf("lost source: %s", got)
	}
	row.Status, row.State = proto.StatusIdle, proto.StateIdle
	if got := c.readiness(&item, row); got != Ready {
		t.Fatalf("idle turn: %s", got)
	}
}
