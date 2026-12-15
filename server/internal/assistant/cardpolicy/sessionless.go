// Package cardpolicy holds pure card-routing and decision-rights classification rules shared by the assistant's
// card lifecycle, internal review, and escalation chain.
//
//persona:layer library

package cardpolicy

import (
	"fmt"

	"github.com/nwverse/persona/server/internal/proto"
)

// IsSessionlessOwnerDecision reports whether ix is an owner-only permission/plan card that has no originating
// session. Such a card is raised by a connector/MCP call the node could not attribute to a pane; no supervisor can
// answer it on the caller's behalf, so the owner decides it in an app.
func IsSessionlessOwnerDecision(ix proto.Interaction) bool {
	if ix.SessionID != "" {
		return false
	}
	return ix.Kind == proto.IxPermission || ix.Kind == proto.IxPlan
}

// SessionlessOwnerAnswerError is the actionable refusal for a sessionless owner decision. It names the owner-app
// path so a supervisor/MCP caller does not interpret the opaque lookup or ownership failure as a missing agent.
func SessionlessOwnerAnswerError(ix proto.Interaction) error {
	kind := "approval"
	if ix.Kind == proto.IxPlan {
		kind = "plan"
	}
	return fmt.Errorf("interaction %s is a sessionless owner %s from an unattributed connector call: only the owner can decide it in the Persona app's Needs you; a supervisor cannot answer it with interaction_answer", ix.ID, kind)
}
