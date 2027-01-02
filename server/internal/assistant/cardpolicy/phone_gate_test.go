package cardpolicy

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestOwnerPhoneDeliveryRequiresOneOfSixDecisions(t *testing.T) {
	for _, dc := range []proto.DecisionClass{proto.DecisionDirection, proto.DecisionOwnerKnows, proto.DecisionOutward, proto.DecisionMoney, proto.DecisionIrreversible, proto.DecisionInPerson} {
		ix := proto.Interaction{Kind: proto.IxPermission, DecisionClass: dc}
		if got, ok := AllowOwnerPhoneDelivery(ix, ""); !ok || got != dc {
			t.Fatalf("lost %q", dc)
		}
		ix.InternalReversible = true
		if _, ok := OwnerDelivery(ix, "", "priority"); ok {
			t.Fatalf("internal approval escalated as %q", dc)
		}
	}
	before := BlockedPhoneDeliveries()
	for _, ix := range []proto.Interaction{{Kind: proto.IxPlan}, {Kind: proto.IxQuestion, ToolName: "ask_user"}, {Kind: proto.IxPermission, ToolName: "example_validate"}, {DecisionClass: "other"}} {
		if _, ok := AllowOwnerPhoneDelivery(ix, ""); ok {
			t.Fatalf("unclassified card reached owner: %+v", ix)
		}
	}
	if BlockedPhoneDeliveries() < before+4 {
		t.Fatal("missing phone gate observations")
	}
	for _, ix := range []proto.Interaction{{Kind: proto.IxPermission, OutwardWrite: true}, {Secret: true}, {Kind: proto.IxElicitation}, {OwnerProposal: true}} {
		if dc, ok := AllowOwnerPhoneDelivery(ix, ""); !ok || !dc.Valid() {
			t.Fatalf("missed hard decision: %+v", ix)
		}
	}
}

func TestOnlyHubOwnerRoutesMayRetainUnclassifiedCards(t *testing.T) {
	for _, source := range []string{"agent_cards_to_owner", "owner_turn_question", "agent_permission", "extension_approval", "device_control", "tool_permission", "confirm_outbound"} {
		ix := proto.Interaction{Kind: proto.IxPermission, ToolName: "Read"}
		want := source == "agent_cards_to_owner" || source == "owner_turn_question"
		if _, ok := DeliveryForSource(ix, "", "", source); ok != want {
			t.Errorf("source %s admitted=%t", source, ok)
		}
		ix.InternalReversible = true
		if _, ok := DeliveryForSource(ix, "", "priority", source); ok {
			t.Errorf("maintenance reached %s", source)
		}
	}
}
