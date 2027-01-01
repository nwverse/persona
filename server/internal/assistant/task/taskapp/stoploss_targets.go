package taskapp

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/stoploss"
)

// StopLossTargets resolves and evaluates the stop-loss target for a running or starting agent. Its fields are
// unexported: the root Service constructs one from its own reads and calls the methods.
type StopLossTargets struct {
	controller func() *stoploss.Controller
	todoChain  func(id string) (partOf, direction string, found bool)
	taskOf     func(ctx context.Context, machine, session string) (todoID string, found bool)
	keys       func(context.Context) (DirectionIdentities, error)
	canonical  func(string) string
	interrupt  func(ctx context.Context, machine, sessionID string) error
	// fixedKeys, when set for one effect round, is reused instead of reading the mapping again.
	fixedKeys DirectionIdentities
}

// NewStopLossTargets constructs the target resolver from the root's narrow reads.
func NewStopLossTargets(controller func() *stoploss.Controller,
	todoChain func(id string) (partOf, direction string, found bool),
	taskOf func(ctx context.Context, machine, session string) (string, bool),
	keys func(context.Context) (DirectionIdentities, error),
	canonical func(string) string,
	interrupt func(ctx context.Context, machine, sessionID string) error) *StopLossTargets {
	return &StopLossTargets{controller: controller, todoChain: todoChain, taskOf: taskOf, keys: keys, canonical: canonical, interrupt: interrupt}
}

// WithKeys returns a copy that reuses one mapping read for a whole effects round.
func (t *StopLossTargets) WithKeys(keys DirectionIdentities) *StopLossTargets {
	copy := *t
	copy.fixedKeys = keys
	return &copy
}

func (t *StopLossTargets) identities(ctx context.Context) (DirectionIdentities, error) {
	if t.fixedKeys != nil {
		return t.fixedKeys, nil
	}
	return t.keys(ctx)
}

func (t *StopLossTargets) buildTarget(ctx context.Context, todoID, fallback, machine, launcher, model, session string, keys DirectionIdentities) (stoploss.Target, error) {
	rootID, dir, err := ResolveStopLossDirection(todoID, fallback, t.todoChain, func(raw string) (string, error) {
		if keys != nil {
			if fixed := keys.Of(raw); fixed != "" {
				return fixed, nil
			}
		}
		// Unknown or unreadable mapping: keep the pre-stable-id value; callers that fail closed handle the error.
		return raw, nil
	})
	if err != nil {
		return stoploss.Target{}, err
	}
	if machine != "" && t.canonical != nil {
		machine = t.canonical(machine)
	}
	return StopLossTarget(todoID, rootID, dir, machine, launcher, model, session), nil
}

// Target resolves one target, reading the direction mapping once.
func (t *StopLossTargets) Target(ctx context.Context, todoID, fallback, machine, launcher, model, session string) (stoploss.Target, error) {
	keys, err := t.identities(ctx)
	if err != nil {
		return stoploss.Target{}, err
	}
	return t.buildTarget(ctx, todoID, fallback, machine, launcher, model, session, keys)
}

// Evaluate resolves the todo behind a node target when needed and evaluates it. A mapping read failure fails closed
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
	resolved, err := t.Target(ctx, tid, target.Direction(), target.Machine(), target.Launcher(), target.Model(), target.Session())
	if err != nil {
		return stoploss.DrainDecision(err.Error())
	}
	return t.controller().Evaluate(resolved)
}

// CheckStart fails the start when an active directive blocks the resolved target.
func (t *StopLossTargets) CheckStart(ctx context.Context, todoID, machine, launcher, model string) error {
	target, err := t.Target(ctx, todoID, "", machine, launcher, model, "")
	if err != nil {
		return err
	}
	return t.controller().CheckNewStart(target)
}

// CheckPostStart cancels the session and returns the blocked decision when a cancel directive matches.
func (t *StopLossTargets) CheckPostStart(ctx context.Context, todoID, machine, launcher, model, sid string) error {
	target, err := t.Target(ctx, todoID, "", machine, launcher, model, sid)
	if err != nil {
		return err
	}
	dec, ok := t.controller().ShouldCancelActive(target)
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

// Drains reports whether a queued plan task is blocked by a drain directive. A mapping read failure fails closed.
func (t *StopLossTargets) Drains(ctx context.Context, todoID, machine, launcher, model string) bool {
	target, err := t.Target(ctx, todoID, "", machine, launcher, model, "")
	if err != nil {
		return true
	}
	return t.controller().Evaluate(target).DrainsNewOnly()
}

// SessionTarget returns the target for one active session during an effects round, reusing the round's keys.
func (t *StopLossTargets) SessionTarget(ctx context.Context, todoID, machine, launcher, model, session string) (stoploss.Target, error) {
	keys, err := t.identities(ctx)
	if err != nil {
		// The effects round already logged the failure and continues with an empty direction.
		keys = nil
	}
	return t.buildTarget(ctx, todoID, "", machine, launcher, model, session, keys)
}
