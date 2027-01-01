package terminal

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
)

// Relay checks a manager-queued message twice. Recheck only lists sessions
// when the original request actually carried an idle-only constraint.
type Relay struct {
	routes   Routes
	turns    Turns
	drivers  RelayDrivers
	sessions RelaySessions
}

type RelayDrivers interface {
	CanFrontQueue(string) bool
	CanInterject(string) bool
	InterruptNative(context.Context, string, string) (bool, error)
}

type RelaySessions interface {
	TerminalAssistant(string, bool) bool
	StopCause(string) proto.StopCause
}

func NewRelay(r Routes, turns Turns, drivers RelayDrivers, sessions RelaySessions) Relay {
	return Relay{r, turns, drivers, sessions}
}

type relayKey struct{}
type priorityKey struct{}
type Priority struct{ urgent, interrupt bool }

func NewPriority(priority string, interrupt bool) Priority {
	return Priority{priority == "urgent" || priority == "p0", interrupt}
}

func (p Priority) Urgent() bool { return p.urgent }

func (p Priority) Interrupt() bool { return p.interrupt }

func WithPriority(ctx context.Context, p Priority) context.Context {
	return context.WithValue(ctx, priorityKey{}, p)
}

func PriorityFrom(ctx context.Context) Priority {
	p, _ := ctx.Value(priorityKey{}).(Priority)
	return p
}

func WithRelay(ctx context.Context, wake bool, p Priority) context.Context {
	ctx = context.WithValue(ctx, relayKey{}, wake)
	if p.urgent || p.interrupt {
		ctx = WithPriority(ctx, p)
	}
	return ctx
}

func RelayWake(ctx context.Context) (bool, bool) {
	wake, relay := ctx.Value(relayKey{}).(bool)
	return wake, relay
}

func (n Relay) Recheck(ctx context.Context, id string, list func(context.Context, bool) []proto.Session) error {
	if wake, ok := RelayWake(ctx); ok {
		return n.Ready(ctx, id, wake, list(ctx, false), PriorityFrom(ctx))
	}
	return nil
}

func RelayBusy() error {
	return sessionexec.Refusal("a2a_session_busy", "A2A delivery is waiting for a live, idle session", nil)
}

func a2aTurnInterrupted() error {
	return sessionexec.Refusal("a2a_turn_interrupted", "interrupted active non-urgent turn for urgent A2A delivery", struct {
		Delivered string `json:"delivered"`
		Retryable bool   `json:"retryable"`
	}{"none", true})
}

func (n Relay) Ready(ctx context.Context, id string, wake bool, rows []proto.Session, opt Priority) error {
	for _, sess := range rows {
		if sess.SessionID != id || sess.Archived || sess.Starting {
			continue
		}
		if sess.QueuedRelayed == 0 && proto.WaitingQueuedCount(sess) == 0 && (sess.Status == proto.StatusIdle || sess.Status == proto.StatusDone) {
			return nil
		}
		if sess.Status == proto.StatusWorking {
			// Opt-in urgent priority on a busy headless Claude assistant conversation may front-queue
			// ahead of normal queued inputs (and optionally interject/send_now) without losing them.
			if opt.urgent && n.drivers.CanFrontQueue(id) {
				return nil
			}
			if opt.interrupt && n.drivers.CanInterject(id) {
				return nil
			}
			// Other busy sessions (Codex, generic runtime, terminal) receive one non-StopUser turn
			// interrupt and ask the manager to retry delivery once the session settles.
			if opt.interrupt {
				if err := n.InterruptBusy(ctx, id, sess.Agent); err != nil {
					return RelayBusy()
				}
				return a2aTurnInterrupted()
			}
			return RelayBusy()
		}
		if sess.QueuedRelayed != 0 || proto.WaitingQueuedCount(sess) != 0 {
			if opt.urgent && n.drivers.CanFrontQueue(id) {
				return nil
			}
			return RelayBusy()
		}
		if !wake || sess.Status != proto.StatusOffline {
			return RelayBusy()
		}
		caps := sess.Capabilities
		if n.sessions.TerminalAssistant(id, false) {
			if caps != nil && !caps.Send {
				return RelayBusy()
			}
			cause := n.sessions.StopCause(id)
			if caps != nil && caps.StopCause != "" {
				cause = caps.StopCause
			}
			if cause != "" && cause != proto.StopIdle && cause != proto.StopRestart {
				return StoppedRefusal(id)
			}
			return nil
		}
		if sess.SourceKind == proto.SourceRuntime && caps != nil &&
			caps.Send && caps.A2AWakeOnSend && (caps.StopCause == "" || caps.StopCause == proto.StopIdle || caps.StopCause == proto.StopRestart) {
			return nil
		}
		return RelayBusy()
	}
	return RelayBusy()
}

// InterruptBusy ends only the active turn. A user stop would fence out
// the urgent delivery when the manager retries after the session settles.
func (n Relay) InterruptBusy(ctx context.Context, id, kind string) error {
	if handled, err := n.drivers.InterruptNative(ctx, id, kind); handled {
		return err
	}
	if _, live := n.routes.input.pane.view.Agent(id); !live {
		if handled, err := n.turns.InterruptOutside(ctx, id); handled {
			return err
		}
	}
	n.routes.input.pane.view.Logf("session %s: sending Esc source=a2a at_ms=%d", id, time.Now().UnixMilli())
	return n.routes.Keys(ctx, id, []string{"esc"}, "")
}
