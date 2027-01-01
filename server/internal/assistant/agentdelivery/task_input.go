package agentdelivery

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/assistant/agentpick"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/outboundonce"
	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// CopyOrZero dereferences p when non-nil or returns the zero value of T.
func CopyOrZero[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}

// OptionalLaunch returns a pointer to prev when known is true, or nil otherwise.
func OptionalLaunch(prev assistantwire.ResolvedLaunchWire, known bool) *assistantwire.ResolvedLaunchWire {
	if !known {
		return nil
	}
	return &prev
}

// ResolvePlanTask picks confirmed when non-nil, else the newest matching started plan task from candidates, else fallback.
func ResolvePlanTask[P any, T any](confirmed *T, candidates []P, taskOf func(P) (T, time.Time, time.Time, bool), fallback func() (T, bool)) *T {
	if confirmed != nil {
		return confirmed
	}
	var best T
	var bestUp, bestCr time.Time
	found := false
	for _, p := range candidates {
		pt, up, cr, ok := taskOf(p)
		if !ok {
			continue
		}
		if !found || up.After(bestUp) || (up.Equal(bestUp) && cr.After(bestCr)) {
			best, bestUp, bestCr, found = pt, up, cr, true
		}
	}
	if found {
		return &best
	}
	if fallback != nil {
		if pt, ok := fallback(); ok {
			return &pt
		}
	}
	return nil
}

// PickTodoLink selects the done-task or open-task agent link function.
func PickTodoLink[F any](done bool, openFn, doneFn F) F {
	if done {
		return doneFn
	}
	return openFn
}

// SuccessorNeedsConfirmed reports whether a task successor needs the owner-confirmed execution plan.
func SuccessorNeedsConfirmed(prev assistantwire.ResolvedLaunchWire, lastMode, todoID string) bool {
	return prev.Capability != "readonly" && (lastMode != proto.ModePlan || prev.Todo == todoID && dispatchcap.NamedWriteCapability(prev.Capability))
}

// LiveTaskAgents splits agents into those that have not stopped and the latest stopped agent when none remain live.
func LiveTaskAgents(agents []proto.Session) (live []proto.Session, last proto.Session) {
	for _, c := range agents {
		if !outboundonce.StoppedAgent(c) {
			live = append(live, c)
		} else if last.SessionID == "" || c.UpdatedAt.After(last.UpdatedAt) {
			last = c
		}
	}
	return live, last
}

// SuccessorAgent resolves the successor session's agent kind from the prior session, resolved launch, or launcher lookup.
func SuccessorAgent(lastAgent string, resolved assistantwire.ResolvedLaunchWire, picked bool, fallback func() string) string {
	agent := lastAgent
	if picked {
		agent = cmp.Or(resolved.Agent, resolved.Runtime)
	}
	if agent == "" && fallback != nil {
		agent = fallback()
	}
	return agent
}

// ApplySuccessorPermissionParams sets boundary constraints and permission_mode on the successor start params.
func ApplySuccessorPermissionParams(params map[string]any, resolved *assistantwire.ResolvedLaunchWire, bc *proto.BoundaryConstraints, lastMode string, picked, readonlyTier, confirmed bool, fit rolepipeline.StartLauncher, allowAll func()) {
	if bc.Active() {
		resolved.BoundaryConstraints, params[proto.ParamBoundaryConstraints] = bc, bc
	}
	if resolved.ReviewModeLimit = lastMode; resolved.PipelineReview && resolved.PromptOnlyReadonly() {
		rolepipeline.NameReviewMode(*resolved, fit, params)
	} else if resolved.PromptOnlyReadonly() && (picked || lastMode == "") {
		params["permission_mode"] = dispatchcap.PromptOnlyReadonlyMode(fit, picked && readonlyTier)
	} else if !confirmed && (!picked || lastMode == "" && resolved.Capability == "full" && resolved.Sources.Capability == "launcher_default") {
		if lastMode != "" {
			params["permission_mode"] = lastMode
		} else if allowAll != nil {
			allowAll()
		}
	}
}

// LoadSuccessorConfirmed loads the owner-confirmed execution plan when needed, clearing it if a later plan phase narrowed permissions.
func LoadSuccessorConfirmed[T any](prev assistantwire.ResolvedLaunchWire, lastMode, todoID string, load func() (*T, error), perm func(*T) string) (*T, error) {
	if !SuccessorNeedsConfirmed(prev, lastMode, todoID) {
		return nil, nil
	}
	confirmed, err := load()
	if err != nil {
		return nil, err
	}
	if lastMode == proto.ModePlan && confirmed != nil && perm(confirmed) != proto.ModePlan {
		return nil, nil
	}
	return confirmed, nil
}

// RenderSuccessorPrompt builds a successor agent's first message while preserving Antigravity
// byte-0 workflow commands ahead of the handoff summary and settled task decisions (only when ownerOK).
func RenderSuccessorPrompt(agent, text, lang string, successor prompts.TaskSuccessor, readonly, ownerOK bool, decisions func() string) string {
	if !ownerOK {
		decisions = nil
	}
	prompt := ""
	if agent == agentprompt.Antigravity {
		if ordered, ok := agentprompt.WorkflowCommand(text); ok {
			successor.Text = ""
			handoff := strings.TrimSpace(prompts.RenderTaskSuccessor(successor))
			if decisions != nil {
				if d := decisions(); d != "" {
					handoff = strings.TrimSpace(handoff + "\n\n" + d)
				}
			}
			prompt = agentprompt.WithContext(agent, ordered, handoff)
		}
	}
	if prompt == "" {
		successor.Text = text
		prompt = prompts.RenderTaskSuccessor(successor)
		if decisions != nil && strings.TrimSpace(prompt) != "" {
			if d := decisions(); d != "" {
				prompt = agentprompt.WithContext("", prompt, d)
			}
		}
	}
	return prompts.WithReadonlyTaskConstraint(prompt, lang, readonly)
}

// ReworkText rebuilds a retry from the saved review, never from replacement text.
func ReworkText(round, cap, maximum int, kind string, checks []assistantwire.ReviewCheck, note string, leader bool) string {
	if taskapp.IsStalledReworkKind(kind) && round <= cap {
		maximum = cap
	}
	if !leader {
		note = BoundDiagnosticExcerpt(note, "", "rework note", 4000)
	}
	return prompts.RenderSuperviseRework(prompts.SuperviseRework{Round: round, Max: maximum, Checks: taskapp.ReworkChecks(checks), Note: note})
}

// SendTaskInput leaves bounded sweeps on their existing deadline. Ordinary
// relays keep their independent lifetime. Manual reviews carry a task-owned
// cancellation signal and must never spawn an untracked send.
func SendTaskInput(ctx context.Context, offline, wait, rework, bounded bool, send func(context.Context) error, logFailure func(error)) (string, error) {
	receipt := "sent to the agent"
	if !bounded {
		budget := 90 * time.Second
		if !rework {
			ctx = context.WithoutCancel(ctx)
		}
		if offline {
			budget = 5 * time.Minute
			receipt = "sent to the agent after resuming it"
			if !rework && !wait {
				go func() {
					c, cancel := context.WithTimeout(ctx, budget)
					defer cancel()
					if err := send(c); err != nil {
						logFailure(err)
					}
				}()
				return "being sent: its agent was closed and is resuming first", nil
			}
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, budget)
		defer cancel()
	}
	if err := send(ctx); err != nil {
		return "", err
	}
	return receipt, nil
}

// TaskRecipient preserves the exact recipient of an inbox retry. Only a
// manual review can authorize resuming the returned stopped session.
func TaskRecipient(agents []proto.Session, retried bool, machine, session string) (proto.Session, bool, error) {
	if len(agents) == 0 {
		return proto.Session{}, false, errors.New("the task has no agent")
	}
	if retried {
		agents = slices.DeleteFunc(agents, func(c proto.Session) bool { return c.MachineID != machine || c.SessionID != session })
		if len(agents) == 0 {
			return proto.Session{}, false, errors.New("the event's agent is no longer available")
		}
	}
	live := slices.DeleteFunc(slices.Clone(agents), outboundonce.StoppedAgent)
	if len(live) > 0 {
		return agentpick.Pick(live), false, nil
	}
	if retried {
		return proto.Session{}, false, errors.New("the event's agent is stopped and read-only")
	}
	return agentpick.Pick(agents), true, nil
}
