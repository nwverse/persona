package ccplugin

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Plans fills a plan card from the session's existing plan state.
type Plans interface {
	PrepareExitPlan(id string, raw []byte, ix *proto.Interaction)
}

// OutsideQuestions coordinates the fallback card with the plugin card.
type OutsideQuestions interface {
	BeforePluginQuestion(context.Context, string)
	DismissOutsideAskFor(string, string)
	HoldOutsideAskFor(string, string)
}

// Review uses the live authorizer to observe terminal answers. The four
// request kinds have different criteria for hand-back and cancellation.
type Review struct {
	auth      *hooks.Authorizer
	ask       func(context.Context, proto.Interaction) (proto.Resolution, bool, error)
	plans     Plans
	questions OutsideQuestions
}

func NewReview(auth *hooks.Authorizer, ask func(context.Context, proto.Interaction) (proto.Resolution, bool, error), plans Plans, q OutsideQuestions) Review {
	return Review{auth, ask, plans, q}
}

// Answer is ready for the plugin protocol encoder. A zero answer gives the
// terminal control. A lost connection needs another generation to ask.
type Answer struct {
	kind       string
	message    string
	card       proto.Interaction
	resolution proto.Resolution
}

const (
	Retry           = "retry"
	Elicitation     = "elicitation"
	RejectPlan      = "reject-plan"
	ApprovePlan     = "approve-plan"
	Deny            = "deny"
	AnswerQuestions = "answers"
	Allow           = "allow"
	AllowSession    = "allow-session"
)

func (a Answer) Kind() string                 { return a.kind }
func (a Answer) Message() string              { return a.message }
func (a Answer) Card() proto.Interaction      { return a.card }
func (a Answer) Resolution() proto.Resolution { return a.resolution }

func (n Review) Decide(ctx context.Context, in hookwire.Input, ix proto.Interaction) Answer {
	sid := string(in.SessionID)
	if in.HookEventName == "Elicitation" {
		if !hooks.ElicitationInteraction(in, &ix) {
			return Answer{}
		}
		res, ok, err := n.ask(ctx, ix)
		if errors.Is(err, hooks.ErrDisconnected) {
			return Answer{kind: Retry}
		}
		if err != nil || !ok {
			return Answer{}
		}
		return Answer{kind: Elicitation, card: ix, resolution: res}
	}
	switch in.ToolName {
	case "ExitPlanMode":
		n.plans.PrepareExitPlan(sid, in.ToolInput, &ix)
		return n.plan(ctx, in, ix)
	case "AskUserQuestion":
		return n.question(ctx, in, ix)
	default:
		return n.permission(ctx, in, ix)
	}
}

func (n Review) plan(ctx context.Context, in hookwire.Input, ix proto.Interaction) Answer {
	ctx, answered, stop := n.auth.Watch(ctx, in)
	defer stop()
	if n.auth.Grace(ctx, answered) {
		return Answer{}
	}
	res, ok, err := n.ask(ctx, ix)
	if errors.Is(err, hooks.ErrDisconnected) {
		return Answer{kind: Retry}
	}
	if answered() || err != nil || !ok || res.Approve == nil {
		return Answer{}
	}

	if !*res.Approve {
		return Answer{kind: RejectPlan, resolution: res}
	}
	return Answer{kind: ApprovePlan, card: ix, resolution: res}
}

func (n Review) question(ctx context.Context, in hookwire.Input, ix proto.Interaction) Answer {
	sid := string(in.SessionID)
	if !hooks.QuestionInteraction(in, &ix) {
		return Answer{}
	}
	if proto.HasDuplicateQuestionText(ix.Questions) {
		return Answer{kind: Deny, message: hooks.DuplicateQuestionReason}
	}
	ctx, answered, stop := n.auth.Watch(ctx, in)
	defer stop()
	if n.auth.Grace(ctx, answered) {
		return Answer{}
	}
	// If a fallback clq_ card is already published for this session, withdraw it synchronously before
	// publishing the replacement ix_ card so each pending question has only one home on the hub.
	n.questions.BeforePluginQuestion(ctx, sid)
	res, ok, err := n.ask(ctx, ix)
	if errors.Is(err, hooks.ErrDisconnected) {
		return Answer{kind: Retry}
	}
	if answered() {
		return Answer{}
	}
	if res.Dismiss {
		// Remember the owner's hand-back so subsequent scans do not resurrect a fallback clq_ card
		// while the computer still displays the same question.
		n.questions.DismissOutsideAskFor(sid, string(in.ToolUseID))
		return Answer{}
	}
	if err == nil && ok && res.Cancel {
		n.questions.HoldOutsideAskFor(sid, string(in.ToolUseID))
		return Answer{kind: Deny, message: prompts.RenderQuestionCancelled()}
	}
	if err != nil || !ok || len(res.Answers) == 0 {
		return Answer{}
	}
	n.questions.HoldOutsideAskFor(sid, string(in.ToolUseID))

	return Answer{kind: AnswerQuestions, resolution: res}
}

func (n Review) permission(ctx context.Context, in hookwire.Input, ix proto.Interaction) Answer {
	ix.Kind, ix.Summary = proto.IxPermission, hooks.ToolSummary(in.ToolName, json.RawMessage(in.ToolInput))
	ctx, answered, stop := n.auth.Watch(ctx, in)
	defer stop()
	if n.auth.Grace(ctx, answered) {
		return Answer{}
	}
	res, ok, err := n.ask(ctx, ix)
	if errors.Is(err, hooks.ErrDisconnected) {
		return Answer{kind: Retry}
	}
	if answered() || err != nil || !ok || res.Allow == nil {
		return Answer{}
	}
	if !*res.Allow {
		msg := res.ReceiptMessage
		if msg == "" {
			msg = res.Message
			if msg == "" {
				msg = "用户在手机上拒绝了这次调用。"
			}
		}
		return Answer{kind: Deny, message: msg}
	}

	if res.Always {
		return Answer{kind: AllowSession}
	}
	return Answer{kind: Allow}
}
