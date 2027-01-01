package terminal

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type Steering interface {
	SteerBlocked(string) bool
	PaneStatus(string, host.Agent, time.Time) string
}

// One interrupt, then wait for positive evidence of settlement. Only the
// caller sends the message, through its ordinary send and receipt path.
func InterruptForSteer(ctx context.Context, interrupt func(context.Context) (bool, error), settled func(context.Context) bool) error {
	ok, err := sessionexec.WaitInterrupt(ctx, interrupt, settled)
	if err != nil {
		return sessionexec.Refusal("steer_interrupt_failed", i18n.T(i18n.From(ctx), "rpc-errors.steer_interrupt_failed"), nil)
	}
	if !ok {
		return sessionexec.Refusal("steer_timeout", i18n.T(i18n.From(ctx), "rpc-errors.steer_timeout"), nil)
	}
	return nil
}

// Steer runs under the send's input lock. Recheck the box after Escape. A host that takes no keys (botmux) queues it.
func (n Input) Steer(ctx context.Context, id, pane string, owner Readiness, status Steering) error {
	a, live := n.pane.view.Agent(id)
	if !live || !n.pane.TypesInto(pane) || a.AgentStatus != proto.StatusWorking || status.SteerBlocked(id) || !owner.SteerGate(id) {
		return nil
	}
	if err := owner.SteerBeforeEscape(ctx, id, pane, inputwire.SendOptions{ReadBox: true}); err != nil {
		return err
	}
	err := InterruptForSteer(ctx, func(ctx context.Context) (bool, error) {
		n.pane.view.Logf("session %s: sending Esc source=steer at_ms=%d", id, time.Now().UnixMilli())
		return false, n.pane.SendKeys(ctx, pane, "esc")
	}, func(ctx context.Context) bool {
		cur, err := n.pane.PaneAgent(ctx, pane)
		return err == nil && cur != nil && sessionexec.AtRest(status.PaneStatus(id, *cur, time.Now()))
	})
	if err != nil {
		return err
	}
	return n.Check(ctx, pane, owner, inputwire.SendOptions{ReadBox: true, LockedSession: id})
}
