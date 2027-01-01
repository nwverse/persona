package hooks

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/hooks/hookreceipt"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type PlanTerminal interface {
	PrepareExitPlan(string, []byte, *proto.Interaction)
	WatchPlan(string, time.Duration, time.Duration, func()) func()
	ResolvePlanApproval(string, string, proto.Interaction, proto.Resolution, bool) string
}
type TranscriptAnswers interface {
	RestoreQuestionFromTranscript(hookwire.Input, string, time.Time) bool
}

// Approvals uses the same receipts and terminal decisions as hook.decided.
type Approvals struct {
	auth         *Authorizer
	questions    *Questions
	receipts     *hookreceipt.Queue
	session      PermissionSession
	checks       PermissionChecks
	card         PermissionCard
	plans        PlanTerminal
	transcript   TranscriptAnswers
	watch, every time.Duration
}

func NewApprovals(auth *Authorizer, questions *Questions, receipts *hookreceipt.Queue) Approvals {
	return Approvals{auth: auth, questions: questions, receipts: receipts}
}
func (a Approvals) WithPermission(s PermissionSession, c PermissionChecks, card PermissionCard) Approvals {
	a.session, a.checks, a.card = s, c, card
	return a
}
func (a Approvals) WithTerminal(plans PlanTerminal, transcript TranscriptAnswers, watch, every time.Duration) Approvals {
	a.plans, a.transcript, a.watch, a.every = plans, transcript, watch, every
	return a
}

func (a Approvals) exitPlan(ctx context.Context, in hookwire.Input, ix proto.Interaction) (any, error) {
	sid := string(in.SessionID)
	if err := a.session.AwaitLoaded(ctx); err != nil {
		return hookwire.Refusal{Message: "Session state unavailable."}, nil
	}
	if a.session.IsGuest(in) {
		return hookwire.Refusal{Message: "Guest sessions cannot change permission mode."}, nil
	}
	a.plans.PrepareExitPlan(sid, in.ToolInput, &ix)
	// The terminal's own dialog may decide the plan while the card still waits (the card is not always
	// withdrawn then): the footer is watched from now, until the card is answered.
	ctx, answered, stop := a.auth.Watch(ctx, in)
	defer stop()
	if a.auth.Grace(ctx, answered) {
		return nil, nil
	}
	decided := &TerminalDecision{}
	askCtx, endAsk := context.WithCancel(context.WithValue(ctx, TerminalKey{}, decided))
	defer endAsk()
	stopWatch := a.plans.WatchPlan(sid, a.watch, a.every, func() {
		decided.Store(true) // the card is withdrawn as decided on the computer, not as a hook that went away
		endAsk()
	})
	res, ok, err := a.card.Ask(askCtx, ix)
	if answered() || err != nil || !ok || res.Approve == nil {
		return nil, err // the watch goes on: the terminal decides, and with it the mode that follows
	}
	stopWatch()
	if !*res.Approve {
		return hookwire.PlanRejection{Resolution: res}, nil
	}
	a.receipts.Save(ix, res, PermissionScope(in), PermissionKey(in))
	mode := a.plans.ResolvePlanApproval(sid, in.PermissionMode, ix, res, false)
	// A bare allow does not close the plan dialog; it needs updatedInput plus a setMode update (2.1.310).
	return hookwire.PlanApproval{Input: in.ToolInput, Mode: mode}, nil
}

func (a Approvals) askQuestion(ctx context.Context, peer *rpc.Peer, req nodeclient.Request, in hookwire.Input, ix proto.Interaction) (any, error) {
	if !QuestionInteraction(in, &ix) {
		return nil, nil
	}
	if proto.HasDuplicateQuestionText(ix.Questions) {
		return hookwire.Refusal{Message: DuplicateQuestionReason}, nil
	}
	if req.Resume && a.transcript.RestoreQuestionFromTranscript(in, req.Attempt, time.Now()) {
		// Several identical calls fit no exact PostToolUse. Hand this attempt back to the terminal and withdraw
		// its restored card instead of waiting for a completion that may never come (#2382).
		Withdraw(peer, ix)
		return nil, nil
	}
	ctx, otherAnswered, stopOther := a.auth.Watch(ctx, in)
	defer stopOther()
	ctx, questionAnswered, stopQuestion, toolUseID := a.questions.Watch(ctx, in, req.Attempt, req.Resume)
	defer stopQuestion()
	answered := func() bool { return otherAnswered() || questionAnswered() }
	ix.ToolUseID = toolUseID
	if a.auth.Grace(ctx, answered) {
		if questionAnswered() {
			// No new ask means askOnce cannot withdraw the resumable card retained by the hub (#2382).
			Withdraw(peer, ix)
		}
		return nil, nil
	}
	res, ok, err := a.card.Ask(ctx, ix)
	if answered() {
		return nil, nil
	}
	if err == nil && ok && res.Cancel {
		return hookwire.Refusal{Message: prompts.RenderQuestionCancelled()}, nil
	}
	if err != nil || !ok || len(res.Answers) == 0 {
		return nil, err
	}

	a.card.LeavePlanMode(in)
	a.receipts.Save(ix, res, PermissionScope(in), PermissionKey(in))
	return hookwire.Answers{Input: in.ToolInput, Resolution: res}, nil
}
