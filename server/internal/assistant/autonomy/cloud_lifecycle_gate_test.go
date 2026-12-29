package autonomy

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/proto"
)

// The cards of creating and deleting a cloud server under autonomous mode (docs/design/machine-cloud-ops.md,
// "Creating and deleting"). Every delete, whatever the provider read of unsaved work, and a create that is not free
// carry the in-person class, which no mode answers for the owner. A create of a free offer carries the money class,
// which autonomous mode may let through. The irreversible class, which the other destructive cloud actions carry, is
// let through too: that is why a delete does not carry it.
func TestCloudLifecycleCardsUnderAutonomousMode(t *testing.T) {
	trustedMain := EvaluateCaller(NewCallerContext(settings.OrchestrationAutonomous, "srv", "main-1").WithRoles(true, false, false, false))
	card := func(class proto.DecisionClass, input string) proto.Interaction {
		return proto.Interaction{Kind: proto.IxPermission, ToolName: "cloud_host_action", MachineID: "srv", SessionID: "main-1",
			DecisionClass: class, ToolInput: json.RawMessage(input)}
	}
	for _, tc := range []struct {
		name    string
		ix      proto.Interaction
		allowed bool
	}{
		{"delete, unsaved work", card(proto.DecisionInPerson, `{"action":"delete","unsaved":"yes","safety":"destructive"}`), false},
		{"delete, unsaved work unknown", card(proto.DecisionInPerson, `{"action":"delete","unsaved":"unknown","safety":"destructive"}`), false},
		{"create, not free", card(proto.DecisionInPerson, `{"action":"create","cost":"paid","safety":"confirm"}`), false},
		{"delete, no unsaved work", card(proto.DecisionInPerson, `{"action":"delete","unsaved":"no","safety":"destructive"}`), false},
		{"an irreversible card, which a delete must not be", card(proto.DecisionIrreversible, `{"action":"force_stop","safety":"destructive"}`), true},
		{"a custom action its extension declares destructive", card(proto.DecisionInPerson, `{"action":"custom","id":"wipe","safety":"destructive"}`), false},
		{"create, free", card(proto.DecisionMoney, `{"action":"create","cost":"free","safety":"confirm"}`), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dec := EvaluateHubCard(trustedMain, tc.ix, false, privacy(false))
			if dec.Allowed() != tc.allowed {
				t.Fatalf("allowed %v (%s), want %v", dec.Allowed(), dec.Reason(), tc.allowed)
			}
			if !tc.allowed && dec.Reason() != "physical_secret_or_form" {
				t.Fatalf("held for %q, want the in-person boundary", dec.Reason())
			}
		})
	}
}
