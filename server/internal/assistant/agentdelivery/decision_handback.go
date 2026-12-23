package agentdelivery

import (
	"context"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

const supervisorHandoff = "supervisor"

// Keep the two pre-execution refusals used before typed delivery receipts.
// Explicit wire evidence, including uncertainty, always takes precedence.
func decisionDelivery(reply proto.SessionSendReceipt, err error) proto.SessionDeliveryState {
	phase := callerror.SessionDelivery(reply, err)
	if phase == proto.SessionDeliveryUnknown {
		switch failure := err.(type) {
		case *i18n.Message:
			if failure.Key == "assistant-tasks.route_offline" {
				return proto.SessionDeliveryNotSent
			}
		case *rpc.Error:
			legacy := (failure.Code == "" || failure.Code == "internal") &&
				strings.EqualFold(strings.TrimSpace(failure.Message), "Authentication required")
			if len(failure.Data) == 0 && (proto.IsAgySignInRefusal(failure.Code) || legacy) {
				return proto.SessionDeliveryNotSent
			}
		}
	}
	return phase
}

func (r decisionAnswerReceipt) FeishuReply() bool {
	return strings.HasPrefix(r.SourceMessage, "feishu-")
}

// MayHandBack uses the same evidence on the first receipt write and when
// handling a route failure. Once a key exists no transport error string
// can substitute for a negative receipt.
func (r decisionAnswerReceipt) MayHandBack(phase proto.SessionDeliveryState, unavailable bool) bool {
	if r.ProbeID == "" {
		return unavailable // routing failed before a recipient was selected
	}
	switch phase {
	case proto.SessionDeliveryNotSent:
		return true
	case proto.SessionDeliveryRejected:
		return r.FeishuReply() // a card still offers an explicit retry
	}
	return false
}

// A later local preflight failure cannot rule out a previously submitted wake.
var ErrDecisionResumePending = errors.New("the original session resume awaits confirmation")

// RefuseDecisionResume records the original target and the handoff obligation
// together. In particular there must be no prepared wake for a locally
// forbidden resume, even if admitting the supervisor signal fails next.
func RefuseDecisionResume(ctx context.Context, machine, session, entity, id string) error {
	p, ok := ctx.Value(probeKey{}).(decisionProbe)
	if !ok || p.receipt.HandbackPending() {
		return nil
	}
	next := *p.receipt
	if next.Resume.Submitted || next.Resume.Ready || next.ProbeID != "" && (!next.Resume.Required ||
		machine != next.ProbeMachine || session != next.ProbeSession || entity != next.recipientEntity() || id != next.ProbeID) {
		return ErrDecisionResumePending
	}
	next.ProbeMachine, next.ProbeSession, next.ProbeID = machine, session, id
	next.Resume.Required, next.Resume.Entity = true, wireids.SessionID(entity)
	return p.handback(next, "resume_not_allowed")
}

// RequestHandback also covers a route with no recipient and an owner's
// explicit decision to hand a previously blocked answer to the supervisor.
func (r *decisionAnswerReceipt) RequestHandback(reason string, persist func(*DecisionAnswerReceipt, *DecisionAnswerReceipt) error) error {
	if r.HandbackPending() {
		return nil
	}
	next := *r
	next.LastError = reason
	return (decisionProbe{receipt: r, persist: persist}).handback(next, supervisorHandoff)
}

func (p decisionProbe) handback(next decisionAnswerReceipt, reason string) error {
	next.HandbackReason, next.ProbePhase, next.NeedsReconcile = reason, proto.SessionDeliveryRejected, true
	if next.Delivery == "blocked" {
		next.Delivery = "pending"
	}
	return p.commit(next)
}
