package agentdelivery

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A wake only makes the original recipient available. The answer uses the
// existing delivery phase and must never be part of this start request.
type decisionResume struct {
	Required  bool `json:"required,omitempty"`
	Submitted bool `json:"submitted,omitempty"`
	Ready     bool `json:"ready,omitempty"`
	Compact   bool `json:"compact,omitempty"`
}

func PrepareDecisionResume(ctx context.Context, machine, session, msgID string) error {
	return prepareDecisionProbe(ctx, machine, session, msgID, true)
}

func HasDecisionProbe(ctx context.Context) bool {
	_, ok := ctx.Value(probeKey{}).(decisionProbe)
	return ok
}

func DecisionUsesResume(ctx context.Context) bool {
	p, ok := ctx.Value(probeKey{}).(decisionProbe)
	return ok && p.receipt.Resume.Required
}

func DecisionResumeCompaction(ctx context.Context) bool {
	p, ok := ctx.Value(probeKey{}).(decisionProbe)
	return ok && p.receipt.Resume.Compact
}

func (p decisionProbe) saveResume(resume decisionResume) error {
	next := *p.receipt
	next.Resume = resume
	if err := p.persist(p.receipt, &next); err != nil {
		return err
	}
	*p.receipt = next
	return nil
}

// ObserveDecisionResume accepts positive live evidence for the original
// recipient after a lost wake reply. An unavailable or stopped row cannot
// prove that an earlier automatic resume is safe to issue again.
func ObserveDecisionResume(ctx context.Context) error {
	p, ok := ctx.Value(probeKey{}).(decisionProbe)
	if !ok || !p.receipt.Resume.Required || p.receipt.Resume.Ready {
		return nil
	}
	resume := p.receipt.Resume
	resume.Ready = true
	return p.saveResume(resume)
}

// StartDecisionSession commits the wake before the first resume RPC. It can
// retry an explicit non-execution, or reconcile an unresolved start by a live
// observation of the exact linked session. A start never submits the answer.
func StartDecisionSession(ctx context.Context, machine string, params map[string]any, compact bool,
	call func(context.Context, string, string, any, any) error, matches func(proto.Session) bool,
	uncertain func(error) bool, afterWrite func(string, error) error,
) error {
	method := assistantwire.DeviceSessionStart
	var reply struct {
		Session proto.Session `json:"session"`
	}
	p, ok := ctx.Value(probeKey{}).(decisionProbe)
	if !ok || !p.receipt.Resume.Required {
		return call(ctx, machine, method, params, &reply)
	}
	if session, _ := params["resume_session_id"].(string); session != p.receipt.ProbeSession || machine != p.receipt.ProbeMachine || params["prompt"] != nil {
		return errors.New("the decision resume target or request changed")
	}
	resume := p.receipt.Resume
	if resume.Submitted || resume.Ready {
		return afterWrite(method, errors.New("the original session resume awaits confirmation"))
	}
	resume.Submitted, resume.Compact = true, compact
	if err := p.saveResume(resume); err != nil {
		return err
	}
	if err := call(ctx, machine, method, params, &reply); err != nil {
		var refusal *rpc.Error
		if uncertain(err) || !errors.Is(err, rpc.ErrNotSent) && !errors.Is(err, rpc.ErrNotWritten) &&
			callerror.Delivered(err) != "none" && !(errors.As(err, &refusal) && refusal.Code == "resume_not_allowed") {
			return afterWrite(method, err)
		}
		resume.Submitted = false
		if saveErr := p.saveResume(resume); saveErr != nil {
			return afterWrite(method, errors.Join(err, saveErr))
		}
		return err
	}
	if !matches(reply.Session) {
		return afterWrite(method, errors.New("the resumed session was not confirmed"))
	}
	return afterWrite(method, ObserveDecisionResume(ctx))
}
