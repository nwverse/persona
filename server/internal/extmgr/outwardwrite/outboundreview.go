package outwardwrite

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

// AutoAllowContractAllows reports whether the outbound review state of a card or connector action permits
// persistent auto-allow options. Only a message card with a complete canonical preview passes; every
// non-message state, a review-required card, an unknown or absent legacy declaration and a failed Describe
// fail closed.
func AutoAllowContractAllows(ctx context.Context, owner func(string) connector.Connector, name string, args json.RawMessage, contracts ...proto.Interaction) bool {
	if len(contracts) > 0 {
		for _, ix := range contracts {
			if ix.RequiresReview || ix.OutboundReviewState != proto.OutboundReviewStateMessage {
				return false
			}
		}
		return true
	}
	c := owner(name)
	if c == nil {
		return false
	}
	a, ok := connector.As[connector.Actions](c)
	if !ok {
		return false
	}
	act, summary, err := a.Describe(ctx, name, args)
	if err != nil {
		return false
	}
	state, requiresReview := connector.ActionOutboundReviewState(name, act, summary)
	return state == proto.OutboundReviewStateMessage && !requiresReview
}

// ApprovalDecisionClass stamps genuine external connector writes with their owner decision class while
// leaving explicit local maintenance operations (InternalMaintenanceApproval) untagged for supervisor routing.
func ApprovalDecisionClass(name string, input json.RawMessage) proto.DecisionClass {
	if proto.InternalMaintenanceApproval(proto.Interaction{Kind: proto.IxPermission, ToolName: name, ToolInput: input}) {
		return ""
	}
	if class := proto.ConnectorVerbDecisionClass(connector.WriteVerb(name)); class.Valid() {
		return class
	}
	return proto.DecisionOutward
}

// ArgsPrivacyText extracts the free-text fields of connector arguments for outbound privacy screening.
func ArgsPrivacyText(args json.RawMessage) string {
	var fields map[string]json.RawMessage
	if json.Unmarshal(args, &fields) != nil {
		return ""
	}
	var parts []string
	for _, key := range []string{"subject", "title", "body", "text", "html", "message", "content", "comment"} {
		if raw := fields[key]; len(raw) > 0 {
			var value string
			if json.Unmarshal(raw, &value) != nil {
				value = string(raw) // also screen structured connector message payloads
			}
			parts = append(parts, value)
		}
	}
	return strings.Join(parts, "\n")
}
