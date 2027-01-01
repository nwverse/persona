package node

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/proto"
)

// workFirstWait is how long herdr has to see the agent take its first message after it was typed, and workFirstPoll
// how often the node looks. Tests doctor.Shorten both.
var workFirstWait, workFirstPoll = 10 * time.Second, 250 * time.Millisecond

// cursorReadyWait bounds how long a Cursor start waits for its input box before typing the first message (tests
// doctor.Shorten it).
var cursorReadyWait = 20 * time.Second

// waitCursorReady waits until herdr no longer calls the new Cursor in pane unknown: it says idle once Cursor's input
// box is up. herdr reports the agent about a second after its process shows, while Cursor is still drawing its
// screen; a first message typed then stays in the box, never submitted (cursor-agent 2026.12.04, with or without
// --trust or --force), and the check below cannot tell that draft from one the user is writing. Past cursorReadyWait
// the message is typed anyway, as before.
func (n *Node) waitCursorReady(ctx context.Context, pane string) {
	deadline := time.Now().Add(cursorReadyWait)
	for {
		a, err := n.paneIO().PaneAgent(ctx, pane)
		if err == nil && a.Agent == cursorAgent && a.AgentStatus != "" && a.AgentStatus != proto.StatusUnknown {
			return
		}
		if errors.Is(err, host.ErrNoAgent) || err == nil && a.Agent != cursorAgent {
			return // gone, or another agent: the first message's check says so
		}
		if time.Now().After(deadline) {
			log.Printf("start in pane %s: Cursor not ready after %s, typing its first message anyway", pane, cursorReadyWait)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(workFirstPoll):
		}
	}
}

// The terminal may have received a paste. Keep session reasons in the
// default language so fleetview can translate them for each reader.
func lostAgyEligibility() string {
	return i18n.T(i18n.Default, "hub-transcript_text.agy_first_eligibility")
}

func (c agyCLI) Ineligible(ctx context.Context, pane string) bool {
	s, err := c.n.readPane(ctx, pane, "visible", 40)
	return err == nil && c.Rejected(s)
}

func (agyCLI) Rejected(s string) bool { return panebind.EligibilityFailed(s) }

func (agyCLI) Refused(after bool) string {
	if after {
		return lostAgyEligibility()
	}
	return i18n.T(i18n.Default, "rpc-errors.agy_eligibility")
}

func (c agyCLI) Reported(a host.Agent) bool { return c.n.agyReported(a) != "" }

func (c agyCLI) PrepareRetry(ctx context.Context, pane, s string) string {
	if err := panebind.ClearOverlay(ctx, pane, s, c.n.agyTrustPorts(nil)); err != nil {
		if errors.Is(err, panebind.ErrEligibility) {
			return lostAgyEligibility()
		}
		log.Printf("start in pane %s: clear agy overlay before retry: %v", pane, err)
		return termflow.LostTimeout
	}
	return ""
}

func (n *Node) workOpening(kind string) termflow.WorkFirst {
	evidence, _ := n.cli(kind).(termflow.FirstReport)
	return termflow.NewWorkFirst(n.terminalInput(), evidence, switchConnection{n}, &n.firstWait, n.firstPromptParent, workFirstWait, workFirstPoll)
}
