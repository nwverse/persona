package terminal

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
)

// quitAgent presses Ctrl+C twice in pane until session id's agent is no longer in it (or in any pane), and never
// closes the pane: the shell the agent ran in stays. An agent that does not quit is refused as not_stopped.
// Quit uses a fresh snapshot of only the named host when one is supplied.
func (n Stops) Quit(ctx context.Context, id, pane string, only host.Host, before func() error) (bool, error) {
	for range n.rounds {
		stopped, err := n.QuitRound(ctx, id, pane, only, only != nil, before)
		if err != nil {
			return false, err
		}
		if stopped {
			return true, nil
		}
	}
	return false, sessionexec.Refusal(NotStopped, "the agent did not quit", nil)
}

// QuitRound is one quitAgent attempt: two Ctrl+C presses, then a bounded wait for the session to leave pane.
// With only and requireFresh, an abandoned start uses the same primitive but every verification refresh must succeed
// for that pane's host; the ordinary quitAgent keeps its tolerant multi-round refresh behavior.
func (n Stops) QuitRound(ctx context.Context, id, pane string, only host.Host, requireFresh bool, before func() error) (bool, error) {
	if requireFresh {
		// Do not let a successful discovery followed by an outage turn the first Ctrl+C pair into an unverified interrupt,
		// and do not send it to a shell after the agent has already left.
		if err := n.local.source.RefreshHostInventory(ctx, false, only); err != nil {
			return false, err
		}
		if a, ok := n.input.pane.view.Agent(id); !ok || a.PaneID != pane {
			return true, nil
		}
	}
	// A guarded retirement must recheck activity before each irreversible action.
	check := func() error {
		if before == nil {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return before()
	}
	if err := check(); err != nil {
		return false, err
	}

	extraKind, extra := n.driver.PrepareQuit(ctx, id, pane, requireFresh)
	if extra > 0 {
		if err := check(); err != nil {
			return false, err
		}
	}
	if err := n.input.pane.SendKeys(ctx, pane, "ctrl+c"); herdr.IsPaneNotFound(err) {
		return false, err
	}
	time.Sleep(200 * time.Millisecond)
	if err := check(); err != nil {
		return false, err
	}
	if err := n.input.pane.SendKeys(ctx, pane, "ctrl+c"); err != nil {
		return false, err
	}
	extraAt := time.Time{}
	if extra > 0 && n.wait >= 400*time.Millisecond {
		extraAt = time.Now().Add(250 * time.Millisecond)
	}
	for deadline := time.Now().Add(n.wait); ; {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		var err error
		if only != nil {
			err = n.local.source.RefreshHostInventory(ctx, false, only)
		} else {
			err = n.local.source.RefreshHostInventory(ctx, false)
		}
		if err == nil {
			a, ok := n.input.pane.view.Agent(id)
			if !ok || a.PaneID != pane {
				return true, nil
			}
			// If earlier Ctrl+C presses only aborted a turn or cleared a draft, follow up with Ctrl+C while still
			// inside Codex's short exit-confirmation window (never on non-Codex panes).
			if extra > 0 && !extraAt.IsZero() && !time.Now().Before(extraAt) {
				extra--
				if extra > 0 {
					extraAt = time.Now().Add(250 * time.Millisecond)
				} else {
					extraAt = time.Time{}
				}
				if a.Agent == extraKind {
					if err := check(); err != nil {
						return false, err
					}
					if err := n.input.pane.SendKeys(ctx, pane, "ctrl+c"); herdr.IsPaneNotFound(err) {
						return false, err
					}
				}
			}
		} else if requireFresh {
			return false, err
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	return false, nil
}
