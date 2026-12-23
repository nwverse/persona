package codereview

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func beginDispatch(d *assistantwire.ReworkDispatch, now time.Time, session, machine string) {
	d.PendingAt, d.PendingSession, d.PendingMachine, d.TurnSeenAt = now, session, machine, time.Time{}
}

func observeDispatchTurn(d *assistantwire.ReworkDispatch, now time.Time) bool {
	if d.PendingAt.IsZero() {
		return false
	}
	if d.TurnSeenAt.IsZero() {
		d.TurnSeenAt = now
	}
	return true
}

func confirmDispatch(d *assistantwire.ReworkDispatch) time.Time {
	seen := d.TurnSeenAt
	*d = assistantwire.ReworkDispatch{}
	return seen
}

// ReworkDispatchPending reports whether a rework delivery attempt is waiting for its receipt.
func ReworkDispatchPending(d assistantwire.ReworkDispatch) bool { return !d.PendingAt.IsZero() }

// BeginReworkDispatch starts an auto-review rework delivery attempt unless one is already dispatched or in flight.
func BeginReworkDispatch(r *assistantwire.ReworkState, now time.Time, session, machine string) bool {
	if !r.ReworkDispatchedAt.IsZero() || !r.ReworkDispatch.PendingAt.IsZero() {
		return false
	}
	beginDispatch(&r.ReworkDispatch, now, session, machine)
	return true
}

// RestartReworkDispatch starts a manual rework delivery attempt, clearing an older unconfirmed receipt.
func RestartReworkDispatch(r *assistantwire.ReworkState, now time.Time) bool {
	if !r.ReworkStartedAt.IsZero() {
		return false
	}
	r.ReworkDispatchedAt, r.ReworkTargetSession, r.ReworkTargetMachine = time.Time{}, "", ""
	beginDispatch(&r.ReworkDispatch, now, "", "")
	return true
}

// CancelReworkDispatch drops an in-flight attempt after a failed send.
func CancelReworkDispatch(r *assistantwire.ReworkState) bool {
	if r.ReworkDispatch.PendingAt.IsZero() {
		return false
	}
	r.ReworkDispatch = assistantwire.ReworkDispatch{}
	return true
}

// ConfirmReworkDispatch records the delivery receipt and joins a turn observed before it.
func ConfirmReworkDispatch(r *assistantwire.ReworkState, now time.Time, session, machine string) bool {
	if r.ReworkDispatch.PendingAt.IsZero() {
		return false
	}
	r.ReworkDispatchedAt, r.ReworkTargetSession, r.ReworkTargetMachine = now, session, machine
	if at := confirmDispatch(&r.ReworkDispatch); !at.IsZero() {
		r.ReworkStartedAt = at
	}
	return true
}

// ObserveReworkTurn applies a matched worker turn: a confirmed dispatch stamps ReworkStartedAt now,
// while an in-flight delivery keeps the early turn for the receipt to join.
func ObserveReworkTurn(r *assistantwire.ReworkState, now time.Time, matched bool) bool {
	if !matched {
		return false
	}
	if !r.ReworkDispatchedAt.IsZero() {
		r.ReworkStartedAt = now
		return true
	}
	return observeDispatchTurn(&r.ReworkDispatch, now)
}

// MatchReworkTarget reports whether the turn source matches the confirmed dispatch target or,
// when pending, the in-flight delivery target. worker performs the remaining worker identity check.
func MatchReworkTarget(r assistantwire.ReworkState, srcSession string, sameMachine func(string) bool, pending bool, now time.Time, worker func() bool) bool {
	targetSession, targetMachine, since := r.ReworkTargetSession, r.ReworkTargetMachine, r.ReworkDispatchedAt
	if pending {
		targetSession, targetMachine, since = r.ReworkDispatch.PendingSession, r.ReworkDispatch.PendingMachine, r.ReworkDispatch.PendingAt
	}
	if srcSession == "" || since.IsZero() || targetSession != "" && srcSession != targetSession ||
		targetMachine != "" && !sameMachine(targetMachine) || now.Before(since) {
		return false
	}
	return worker()
}

type reworkDeliveredKey struct{}

// WithReworkDelivered carries a callback invoked once the node accepts a rework send, before
// any feed write, so delivery confirmation does not depend on the feed write succeeding.
func WithReworkDelivered(ctx context.Context, fn func(context.Context, proto.Session)) context.Context {
	return context.WithValue(ctx, reworkDeliveredKey{}, fn)
}

// NotifyReworkDelivered invokes the context's rework delivery callback when present.
func NotifyReworkDelivered(ctx context.Context, c proto.Session) {
	if fn, _ := ctx.Value(reworkDeliveredKey{}).(func(context.Context, proto.Session)); fn != nil {
		fn(ctx, c)
	}
}

// ErrText renders an error for a review failure reason, or "the node made none" for nil.
func ErrText(err error) string {
	if err == nil {
		return "the node made none"
	}
	return err.Error()
}

type turnStartSourceKey struct{}

// WithTurnStartSource tags ctx with the session whose turn start triggered this work.
func WithTurnStartSource(ctx context.Context, machine, session string) context.Context {
	if machine == "" || session == "" {
		return ctx
	}
	return context.WithValue(ctx, turnStartSourceKey{}, [2]string{machine, session})
}

// TurnStartSourceFrom returns the session tagged by WithTurnStartSource, or two empty strings.
func TurnStartSourceFrom(ctx context.Context) (string, string) {
	src, _ := ctx.Value(turnStartSourceKey{}).([2]string)
	return src[0], src[1]
}
