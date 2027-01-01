package integration_test

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/proto"
)

// Hiding dispatched Agents is a reversible display preference: the assistant changes it directly, on or off,
// without an approval card, and the decision history keeps the previous value for undo.
func TestTheAssistantChangesHideDispatchedAgentsDirectly(t *testing.T) {
	ctx := t.Context()
	store := newDurableBatchMemStore()
	if err := store.PutSetting(ctx, "assistant", map[string]any{
		"main":                             "main-sess",
		"machine_id":                       "server",
		"main_machine_id":                  "server",
		"orchestration_policy":             permissions.OrchestrationAutonomous,
		"auto_approve_reversible_settings": true,
	}); err != nil {
		t.Fatal(err)
	}
	hub := newBatchTestHub("en", true, assistant.Device{ID: "server", Name: "Dev Host", Online: true, Reachable: true})
	hub.sessions["server"] = []proto.Session{{MachineID: "server", SessionID: "main-sess", Assistant: true}}
	s := newBatchService(t, hub, store)

	stored := func() bool {
		var on bool
		if _, err := store.Setting(ctx, settings.HideDispatchedAgentsKey, &on); err != nil {
			t.Fatal(err)
		}
		return on
	}

	for _, to := range []bool{false, true, false} {
		res := callSettingsTool(ctx, s, "main-sess", map[string]any{"action": "set", "key": settings.HideDispatchedAgentsKey, "value": to})
		if res.IsError {
			t.Fatalf("set %v failed: %s", to, toolResultText(res))
		}
		// A card may be published just after the tool returns; give the event a short grace window.
		select {
		case card := <-hub.cards:
			t.Fatalf("no confirmation card should be shown for a reversible display setting, got %+v", card)
		case <-time.After(300 * time.Millisecond):
		}
		if got := stored(); got != to {
			t.Fatalf("stored=%v, want %v", got, to)
		}
		if !strings.Contains(toolResultText(res), "hide_dispatched_agents") {
			t.Fatalf("unexpected tool result: %q", toolResultText(res))
		}
	}
}
