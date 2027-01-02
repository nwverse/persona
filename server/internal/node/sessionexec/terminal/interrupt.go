package terminal

import (
	"context"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Turns owns evidence that the foreground or a background job is still running.
type Turns interface {
	InterruptOutside(context.Context, string) (bool, error)
	TurnOver(string) bool
	BackgroundRuns(string) bool
}

type QueueWatch interface {
	TranscriptPath(string) string
	Interrupted(string, string, os.FileInfo)
}

type Drivers interface {
	PaneDriver(string, string, inputwire.Message, inputwire.SendOptions, string) Driver
}

type Driver interface {
	Send(context.Context, string) error
	EscStops(context.Context, string, host.Agent, bool) bool
}

type Turn struct {
	routes  Routes
	turns   Turns
	watch   QueueWatch
	drivers Drivers
}

func NewTurn(routes Routes, turns Turns, watch QueueWatch, drivers Drivers) Turn {
	return Turn{routes, turns, watch, drivers}
}

// InterruptTurn bypasses the input queue so a blocked send never holds Stop back.
func (n Turn) InterruptTurn(ctx context.Context, id string) (bool, error) {
	if _, live := n.routes.input.pane.view.Agent(id); !live {
		// A claude outside Persona's panes (the desktop app's, another terminal's): through its inbox (claudebg.go).
		if handled, err := n.turns.InterruptOutside(ctx, id); err != nil {
			return false, err
		} else if handled {
			return true, nil
		}
	}
	if err := n.routes.input.switches.Refusal(id); err != nil { // as keys says it, before the turn's state
		return false, err
	}
	// Resolve once, then judge the agent on that actual route. paneFor may discover a host agent or an outside
	// tmux Claude that the first lookup did not know; both need the same no-Esc-on-idle guard (#10827).
	pane, err := n.routes.PaneFor(ctx, id)
	over := n.turns.TurnOver(id) // before the key: the Escape itself may end a turn
	background := over && n.turns.BackgroundRuns(id)
	if err == nil {
		a, live := n.routes.input.pane.view.Agent(id)
		if !n.drivers.PaneDriver(id, a.Agent, inputwire.Message{}, inputwire.SendOptions{}, "").EscStops(ctx, pane, a, live) {
			if !live {
				// There is no host agent for turnOver here: the owner's own word proves the foreground is over. Keep the
				// background-specific result on this route too, instead of reporting plain not_running (#10828).
				background = n.turns.BackgroundRuns(id)
			}
			if background {
				// No Escape goes into a finished turn's box (#10827), but a background command still running is not a
				// successful interruption either: keep #10828's explicit outcome and terminal recovery instruction.
				return false, sessionexec.Refusal(proto.CodeTurnOverBackground, i18n.T(i18n.From(ctx), "rpc-errors."+proto.CodeTurnOverBackground), nil)
			}
			return false, nil
		}
	}
	qPath := n.watch.TranscriptPath(id)
	qStat, _ := os.Stat(qPath) // nil without a transcript
	n.routes.suggestions.Drop(id)
	if err != nil {
		return false, err
	}
	n.routes.input.pane.view.Logf("session %s: sending Esc source=session.interrupt at_ms=%d", id, time.Now().UnixMilli())
	if err := n.routes.input.pane.SendKeys(ctx, pane, "esc"); err != nil {
		return false, err
	}
	n.watch.Interrupted(id, qPath, qStat)
	return true, nil
}
