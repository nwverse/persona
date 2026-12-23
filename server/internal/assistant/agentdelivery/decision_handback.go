package agentdelivery

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const supervisorHandoff = "supervisor"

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
		machine != next.ProbeMachine || session != next.ProbeSession || entity != next.resumeEntity() || id != next.ProbeID) {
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
