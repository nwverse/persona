package cardpolicy

import (
	"errors"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolcaps"
)

var ErrNotOwnerDecision = errors.New("this decision cannot be escalated to the owner")

var blockedPhoneDeliveries atomic.Uint64

func BlockedPhoneDeliveries() uint64 { return blockedPhoneDeliveries.Load() }

// AllowOwnerPhoneDelivery admits only the six owner decisions. A priority,
// delegation or an unclassified permission alone is never a decision.
func AllowOwnerPhoneDelivery(ix proto.Interaction, screenReason string) (proto.DecisionClass, bool) {
	if !ix.InternalReversible {
		if ix.DecisionClass.Valid() {
			return ix.DecisionClass, true
		}
		if HardOwnerOnlyDirect(ix, screenReason) {
			dc := HardOwnerDecisionClass(ix, screenReason)
			if dc.Valid() {
				return dc, true
			}
		}
		if ix.IsOutwardCard() {
			return proto.DecisionOutward, true
		}
		if PlanRings(ix) || proto.HasStructuredAuthChallenge(ix) || RuleUserWorkCard(ix, false, proto.WorkState{}) {
			return proto.DecisionInPerson, true
		}
		if ix.Kind == proto.IxPermission {
			if dc := ownercard.PermissionClass(ix); dc.Valid() {
				return dc, true
			}
		}
		if ix.Kind == proto.IxQuestion && toolcaps.ForQuestion(ix.ToolName).Ask() {
			switch QuestionOwnerSource(ix) {
			case "secret_form":
				return proto.DecisionInPerson, true
			case "plan_money":
				return proto.DecisionMoney, true
			case "decision_direction":
				return proto.DecisionDirection, true
			case "decision_owner_knows":
				return proto.DecisionOwnerKnows, true
			case "decision_outward":
				return proto.DecisionOutward, true
			case "decision_irreversible":
				return proto.DecisionIrreversible, true
			}
		}
	}
	blockedPhoneDeliveries.Add(1)
	return "", false
}

// DeliveryForSource preserves the hub's owner route without inventing a
// decision class. Neither the caller nor an escalation can select this source.
func DeliveryForSource(ix proto.Interaction, screenReason, whyOwner, source string) (proto.Interaction, bool) {
	if !ix.InternalReversible && (source == "agent_cards_to_owner" || source == "owner_turn_question") {
		return ix, true
	}
	if ProtectedInternalCardSource(source) {
		whyOwner = ""
	}
	return OwnerDelivery(ix, screenReason, whyOwner)
}

// OwnerDelivery stamps an explicit escalation reason only when it describes
// one of the same decisions. Reversible internal writes can never escalate.
func OwnerDelivery(ix proto.Interaction, screenReason, whyOwner string) (proto.Interaction, bool) {
	if !ix.DecisionClass.Valid() {
		ix.DecisionClass = AskUserDecisionClass(whyOwner, "")
	}
	dc, ok := AllowOwnerPhoneDelivery(ix, screenReason)
	ix.DecisionClass = dc
	return ix, ok
}
