package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/proto"
)

// steerBlocked covers local asks that have not reached the hub yet, and the
// manager's pending cards that a runtime's working row may not show.
func (n *Node) steerBlocked(id string) bool {
	if n.hasPendingInteraction(id) || n.WaitsForInput(id) || n.books().Switches().Unrecorded(id) != nil {
		return true
	}
	if n.state != nil {
		st, _ := n.state.Get(id)
		if st.PendingSwitch() != nil || st.Compaction().Running() {
			return true
		}
	}
	return n.runtimes != nil && n.runtimes.Compacting(id)
}

// steerRuntime returns whether the send should carry native steer. A runtime
// with no native steer must acknowledge an interrupt or publish a settled row.
func (n *Node) steerRuntime(ctx context.Context, h *runtimeowner.Conn, id string, assistant bool) (bool, error) {
	row, _ := h.Row(id)
	if row.BlocksSteer() || n.SteerBlocked(id) {
		return false, nil
	}
	agy := h.Traits().CompanionSteer
	if row.Status != proto.StatusWorking {
		// The Assistant companion owns the active prompt. Its row may still
		// describe the previous reply when it receives the follow-up.
		return assistant && agy, nil
	}
	caps := h.Facts().Hello().Caps
	if agy || caps.Steer {
		return true, nil
	}
	if !caps.Interrupt {
		return false, sessionexec.Refusal("steer_interrupt_failed", i18n.T(i18n.From(ctx), "rpc-errors.steer_interrupt_failed"), nil)
	}
	return false, termflow.InterruptForSteer(ctx, func(ctx context.Context) (bool, error) {
		outcome, err := n.interruptRuntimeTurn(ctx, h, id, false, "steer", "steer_interrupt")
		return outcome == agentexec.InterruptSettled, err
	}, func(context.Context) bool {
		current, ok := h.Row(id)
		return ok && sessionexec.AtRest(current.Status)
	})
}

// Until Claude writes text or uses a tool, leave the current prompt running
// and let the follow-up take its ordinary queue path. Stop remains explicit.
func canSteerClaude(n *Node, id string) bool {
	f, err := n.files().Open(id)
	return err == nil && n.output().Refresh(id, f) == nil && f.ClaudeTurnHasProgress()
}

func (n *Node) steerOutside(ctx context.Context, id string) error {
	c, ok := n.outsideClaude(id)
	if !ok || c.Status != "busy" || n.SteerBlocked(id) || !canSteerClaude(n, id) {
		return nil
	}
	return termflow.InterruptForSteer(ctx, func(ctx context.Context) (bool, error) {
		if pane := outsidePane(c); pane != "" {
			if err := n.terminalInput().Check(ctx, pane, n.cli("claude"), inputwire.SendOptions{ReadBox: true}); err != nil {
				return false, err
			}
			if !canSteerClaude(n, id) {
				return true, nil // a new prompt may have arrived during the screen read
			}
			n.logf("session %s: sending Esc source=steer_outside at_ms=%d", id, time.Now().UnixMilli())
			return false, n.paneIO().SendKeys(ctx, pane, "esc")
		}
		_, err := n.InterruptOutside(ctx, id)
		return false, err
	}, func(context.Context) bool {
		cur, ok := n.outsideClaude(id)
		return ok && claude.MapBgStatus(cur.Status) == proto.StatusIdle
	})
}
