package taskapp

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/stoploss"
)

// StopLossTargets tell what a running or starting Agent is to the stop-loss: its computer, model, task and direction.
// A directive names a direction by the id it keeps (#52733), a task by the conversation that leads it.
type StopLossTargets struct {
	controller func() *stoploss.Controller
	todoChain  func(id string) (partOf, kept, lead string, found bool)
	taskOf     func(ctx context.Context, machine, session string) (todoID string, found bool)
	directions func(context.Context) (supervisionstore.DirectionKeys, error)
	canonical  func(string) string
	interrupt  func(ctx context.Context, machine, sessionID string) error
}

// StopLossTargetOf is the target of one Agent, every direction read with one look at the seats. fallback is the
// direction of an Agent whose task names none.
type StopLossTargetOf func(todoID, fallback, machine, launcher, model, session string) stoploss.Target

// NewStopLossTargets constructs the target resolver from the root's narrow reads.
func NewStopLossTargets(controller func() *stoploss.Controller,
	todoChain func(id string) (partOf, kept, lead string, found bool),
	taskOf func(ctx context.Context, machine, session string) (string, bool),
	directions func(context.Context) (supervisionstore.DirectionKeys, error),
	canonical func(string) string,
	interrupt func(ctx context.Context, machine, sessionID string) error) *StopLossTargets {
	return &StopLossTargets{controller: controller, todoChain: todoChain, taskOf: taskOf, directions: directions, canonical: canonical, interrupt: interrupt}
}

// Round reads the seats for the targets of one change. Unread is the error, and only the error: the targets it then
// gives name no direction, as the conversation in its place could name another. What matches by computer, model or for
// all still matches them; whoever must not go on without the direction stops at the error.
func (t *StopLossTargets) Round(ctx context.Context) (StopLossTargetOf, error) {
	directions, err := t.directions(ctx)
	return func(todoID, fallback, machine, launcher, model, session string) stoploss.Target {
		rootID, direction := ResolveStopLossRootTodo(todoID, func(id string) (string, string, bool) {
			partOf, kept, lead, found := t.todoChain(id)
			switch {
			case err != nil:
				return partOf, "", found
			case kept != "":
				return partOf, directions.Stored(kept), found
			case lead != "":
				return partOf, directions.Fixed(lead), found
			}
			return partOf, "", found
		})
		if direction == "" && err == nil && fallback != "" {
			direction = directions.Fixed(fallback)
		}
		if machine != "" && t.canonical != nil {
			machine = t.canonical(machine)
		}
		return StopLossTarget(todoID, rootID, direction, machine, launcher, model, session)
	}, err
}

// Evaluate resolves the todo behind a node target when needed and evaluates it. Seats that cannot be read fail closed
// with a drain decision.
func (t *StopLossTargets) Evaluate(ctx context.Context, target stoploss.Target) stoploss.Decision {
	tid := strings.TrimPrefix(target.Workflow(), "todo:")
	if tid == target.Workflow() {
		tid = ""
	}
	if tid == "" && target.Machine() != "" && target.Session() != "" && t.taskOf != nil {
		if id, ok := t.taskOf(ctx, target.Machine(), target.Session()); ok {
			tid = id
		}
	}
	targetOf, err := t.Round(ctx)
	if err != nil {
		return stoploss.DrainDecision(err.Error())
	}
	return t.controller().Evaluate(targetOf(tid, target.Direction(), target.Machine(), target.Launcher(), target.Model(), target.Session()))
}

// CheckStart fails the start when an active directive blocks the resolved target.
func (t *StopLossTargets) CheckStart(ctx context.Context, todoID, machine, launcher, model string) error {
	targetOf, err := t.Round(ctx)
	if err != nil {
		return err
	}
	return t.controller().CheckNewStart(targetOf(todoID, "", machine, launcher, model, ""))
}

// CheckPostStart cancels the session and returns the blocked decision when a cancel directive matches.
func (t *StopLossTargets) CheckPostStart(ctx context.Context, todoID, machine, launcher, model, sid string) error {
	targetOf, err := t.Round(ctx)
	if err != nil {
		return err
	}
	dec, ok := t.controller().ShouldCancelActive(targetOf(todoID, "", machine, launcher, model, sid))
	if !ok {
		return nil
	}
	if machine != "" && sid != "" && t.interrupt != nil {
		ictx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		_ = t.interrupt(ictx, machine, sid)
		cancel()
	}
	return stoploss.NewBlockedError(dec)
}

// Drains reports whether a queued plan task is blocked by a drain directive. Seats that cannot be read fail closed.
func (t *StopLossTargets) Drains(ctx context.Context, todoID, machine, launcher, model string) bool {
	targetOf, err := t.Round(ctx)
	return err != nil || t.controller().Evaluate(targetOf(todoID, "", machine, launcher, model, "")).DrainsNewOnly()
}
