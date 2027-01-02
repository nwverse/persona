package outwardwrite

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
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
func ApprovalDecisionClass(name string, internal bool) proto.DecisionClass {
	if class := proto.ConnectorVerbDecisionClass(connector.WriteVerb(name)); class.Valid() {
		return class
	}
	if internal && !connectorwire.KeptVerb(name) && !connectorwire.SensitiveWriteName(name) && !proto.OutwardMessageChannel(name) {
		return ""
	}
	return proto.DecisionOutward
}

// Classify uses the frozen gate result. Never infer supervisor authority from a tool name or input.
func Classify(ix *proto.Interaction, prep *connector.PreparedAction, ownerOnly bool) proto.DecisionClass {
	ix.DecisionClass = ApprovalDecisionClass(ix.ToolName, prep.InternalReversible() && !ownerOnly)
	ix.InternalReversible = ix.DecisionClass == ""
	if ix.InternalReversible && proto.InternalMaintenanceApproval(*ix) {
		ix.OutboundReviewState = ""
		return ""
	}
	ix.InternalReversible = false
	if ix.DecisionClass == "" {
		ix.DecisionClass = proto.DecisionOutward
	}
	ix.OutwardWrite = ix.DecisionClass == proto.DecisionOutward
	ix.EnforceMessagePreviewReviewFloor()
	return ix.DecisionClass
}

func Authorized(ix proto.Interaction, r proto.Resolution, ownerOnly bool, now time.Time) bool {
	if ix.InternalReversible {
		return !ownerOnly && proto.MaintenanceAllowed(ix, r, now)
	}
	return r.UserAllowed() || !ownerOnly && proto.AutonomousAllowed(ix, r, now)
}

// WaitInternal never detaches or replays an internal authorization.
func WaitInternal(ctx context.Context, ix proto.Interaction, op approval.Operation, ask func(context.Context, proto.Interaction) (proto.Resolution, error)) (approval.Outcome, error) {
	if !proto.InternalMaintenanceApproval(ix) || op.Apply == nil || op.OwnerOnly {
		return approval.Outcome{}, fmt.Errorf("%w: invalid internal approval", approval.ErrNotApplied)
	}
	r, err := ask(ctx, ix)
	if err != nil {
		return approval.Outcome{}, fmt.Errorf("%w: %w", approval.ErrNotApplied, err)
	}
	if ctx.Err() == nil && proto.MaintenanceAllowed(ix, r, time.Now()) {
		text, err := op.Apply(ctx, r)
		return approval.Outcome{Text: text, CardRegistered: true}, err
	}
	return approval.Outcome{NotApplied: true, CardRegistered: true, Text: "Internal write refused. No supervisor approved this change. Ask the main conversation to perform it."}, nil
}

// DurableReplayInteraction rebuilds the interaction of a persisted connector approval for replay,
// resolving its outbound review state and enforcing the message preview review floor.
func DurableReplayInteraction(toolName string, toolInput json.RawMessage, class proto.DecisionClass, private bool, preview *proto.ApprovalMessagePreview, state proto.OutboundReviewState, summary string) proto.Interaction {
	ix := proto.Interaction{
		Kind: proto.IxPermission, ToolName: toolName, ToolInput: toolInput,
		DecisionClass: class, OutwardWrite: class == proto.DecisionOutward,
		Private: private, MessagePreview: preview, OutboundReviewState: state, Summary: summary,
	}
	ix.NormalizeOutboundReviewState()
	if ix.OutboundReviewState == "" {
		ix.OutboundReviewState = proto.OutboundReviewStateUnknown
	}
	ix.EnforceMessagePreviewReviewFloor()
	return ix
}

// PrivacyCheck shares the result for identical content between the gate and its prepared card.
func PrivacyCheck(review *bool, enabled bool, screen func(context.Context, string) bool) func(context.Context, string) bool {
	var last string
	return func(ctx context.Context, text string) bool {
		if text == "" || !enabled {
			return false
		}
		if last != text {
			*review = screen(ctx, text)
			last = text
		}
		return *review
	}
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

// SettleWait preserves a known apply result and releases sibling callers only
// when the wait ended before a card could be registered.
func SettleWait(ctx context.Context, prep *connector.PreparedAction, op approval.Operation, outcome approval.Outcome, res *proto.ToolResult, err error, offline bool, logf func(string, ...any)) proto.ToolResult {
	name := prep.Action()
	notApplied := errors.Is(err, approval.ErrNotApplied) || errors.Is(err, approval.ErrStale)
	if res != nil && (err == nil || notApplied) {
		return *res
	}
	if err != nil {
		logf("connector %s %s: %v", name, WaitErrorVerb(notApplied, offline), err)
	}
	waitRes, release := ConnectorWaitResult(
		name, outcome.Text, op.Denied, op.Unanswered,
		err, ctx.Err(),
		outcome.RefusedWithoutCard, outcome.NotApplied, outcome.CardRegistered, outcome.CardRegistrationUnknown,
		offline, notApplied, res,
	)
	if release {
		prep.Release()
	} else {
		prep.Discard()
	}
	return waitRes
}
