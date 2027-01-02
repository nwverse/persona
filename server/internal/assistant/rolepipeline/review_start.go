package rolepipeline

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// TrustsReviews reports whether a pipeline may run a review on its Agent's instructions alone. A visitor's, the inbox's and
// any other outward work starts in plan (HoldToPlan), as does work under a read-only caller. The owner's own to-do has no caller.
// starting also asks what the caller reads right now; a later stage goes on with the answer its pipeline started with.
func TrustsReviews(inboxOrVisitor, hasCaller, starting bool, caller func() (outward, reading bool, ceiling string)) bool {
	if inboxOrVisitor || !hasCaller {
		return !inboxOrVisitor
	}
	outward, reading, ceiling := caller()
	return !outward && !(starting && reading) && ceiling != "readonly"
}

type startingKey struct{}

// WithStart marks ctx as the start of a pipeline's plan, whose first stage also answers for what its caller reads right now.
func WithStart(ctx context.Context) context.Context {
	return context.WithValue(ctx, startingKey{}, true)
}

// Starting reports whether ctx is WithStart's. A stage that starts later, or again, asks without it.
func Starting(ctx context.Context) bool { return ctx.Value(startingKey{}) != nil }

// TaskReadonlyMode records what keeps a task's resolved launch read-only: a review's own answer, within the mode of a card
// the owner approved, else setting.
func TaskReadonlyMode(r assistantwire.ResolvedLaunchWire, approved func() bool, setting func() string) assistantwire.ResolvedLaunchWire {
	if !r.PipelineReview {
		return r.WithReadonlyMode(setting())
	}
	if approved() {
		r.ReviewModeLimit = proto.ModeDefault
	}
	return r
}

// ReviewReadonlyMode is what holds a started review back, for its stage's record; "" for any other start.
func ReviewReadonlyMode(r *assistantwire.ResolvedLaunchWire) string {
	if r == nil || !r.PipelineReview {
		return ""
	}
	return r.ReadonlyMode
}

// StartLauncher is a launcher that also says which mode it takes at a start: "" for one it does not take, whatever its
// computer lists.
type StartLauncher interface {
	dispatchcap.TaskLauncher
	StartMode(string) string
}

// NameReviewMode names the mode a review on instructions alone starts in. Without one the start would plan and wait. An
// Agent that does not take that mode gets none: its computer refuses a start that names one.
func NameReviewMode(r assistantwire.ResolvedLaunchWire, fit StartLauncher, params map[string]any) {
	if !r.PipelineReview || !r.PromptOnlyReadonly() {
		return
	}
	if mode := fit.StartMode(dispatchcap.ReviewMode(fit, r.ReviewModeLimit)); mode != "" {
		params["permission_mode"] = mode
	} else {
		delete(params, "permission_mode")
	}
}

// PlanRequired refuses a read-only start that may only plan, on a launcher whose Agent takes no plan: instructions alone
// would leave that Agent free to write.
func PlanRequired(launcher string) error {
	return i18n.Err("assistant-tasks.plan_mode_required", i18n.Args{"launcher": launcher})
}

// errWokenReading: an Agent started without a plan leaves no record of the turn that asked for it, so its later stages
// would count as the conversation's own.
var errWokenReading = errors.New("an external watch opened this turn, so agent_start starts no read-only work here; use task_plan, which keeps that work in plan mode until the user taps Start. Nothing was started")

// errPlanOnlyWork: the to-do's reading was asked for by an untrusted source, and nothing here asks the owner about writing.
var errPlanOnlyWork = errors.New("this to-do's work came from an untrusted source and stays in plan mode until the user taps Start, so agent_start gives it no Agent that may write; continue it with task_plan (continues and continues_why), or start it read-only. Nothing was started")

// NameDirectMode is NameReviewMode for a start without a plan. It refuses one that had to stay in plan: no card here asks
// the owner about writing. woken says an external watch opened the caller's turn, planOnly that the to-do still waits for
// the owner's Start.
func NameDirectMode(r assistantwire.ResolvedLaunchWire, fit StartLauncher, launcher string, params map[string]any, woken bool, planOnly, trusted func() bool) error {
	NameReviewMode(r, fit, params)
	planned := params["permission_mode"] == proto.ModePlan
	switch {
	case r.Capability != "readonly":
		if !planned && planOnly() {
			return errPlanOnlyWork
		}
		return nil
	case woken:
		return errWokenReading
	case !planned && !trusted():
		return PlanRequired(launcher)
	}
	return nil
}

// HoldToPlan names plan for a read-only start that nobody the hub trusts approved, or refuses it (PlanRequired).
func HoldToPlan(fit StartLauncher, launcher string, params map[string]any) error {
	if fit.StartMode(proto.ModePlan) == "" {
		return PlanRequired(launcher)
	}
	params["permission_mode"] = proto.ModePlan
	return nil
}

// ReviewOnInstructions turns a review's start, which its computer refused before anything ran because it cannot hold the
// Agent to read-only, into one of the same Agent on its instructions.
func ReviewOnInstructions(err error, r *assistantwire.ResolvedLaunchWire, fit StartLauncher, params map[string]any) bool {
	next, again := relyOnInstructions(*r, err)
	if !again {
		return false
	}
	*r = next
	delete(params, "enforce_readonly")
	NameReviewMode(next, fit, params)
	return true
}

// relyOnInstructions is the launch to try next when err is an older computer's refusal to hold a review's Agent to
// read-only before anything ran, and the launch has not already been marked ReadonlyModeInstructions.
func relyOnInstructions(resolved assistantwire.ResolvedLaunchWire, err error) (assistantwire.ResolvedLaunchWire, bool) {
	refusal, ok := errors.AsType[*rpc.Error](err)
	var data struct {
		Delivered string `json:"delivered"`
	}
	if !ok || refusal.Code != "readonly_unsupported" || json.Unmarshal(refusal.Data, &data) != nil || data.Delivered != "none" ||
		!resolved.PipelineReview || resolved.ReadonlyMode == assistantwire.ReadonlyModeInstructions {
		return resolved, false
	}
	return resolved.WithReadonlyMode(assistantwire.ReadonlyModeInstructions), true
}
