package node

import (
	"context"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/node/nodekit"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/screen"
)

// codexApprovalPane identifies a live terminal occupant during one app-server
// connection. A child uses the ancestor's pane unless it has a pane of its own.
type codexApprovalPane struct {
	session, pane string
	pid           int
	remote        *codexdaemon.Remote
}

type codexApprovalRequest struct{ thread, id string }

type codexApprovalEvidence struct {
	command string
	settled uint64 // settlement sequence, zero until the app-server confirms resolution
}

// codexApprovalCardView also looks above the capture when its bottom rows look
// like a dialog but have no recognizable title. Keep the original capture and
// revision, and use the larger read only when both reads show the same rows.
func (n *Node) codexApprovalCardView(ctx context.Context, pane, text string) screen.CodexScreen {
	view := screen.ReadCodex(text)
	if view.View != screen.CodexDialog {
		return view
	}
	whole, err := n.readPane(ctx, pane, "visible", screen.DialogPaneLines)
	if err != nil {
		return view
	}
	rows, full := contentRows(screenRows(text)), contentRows(screenRows(whole))
	if len(full) <= len(rows) || !slices.Equal(rows, full[len(full)-len(rows):]) {
		return view
	}
	if approval := screen.NativeCodexApproval(whole); approval != nil {
		return screen.CodexScreen{View: screen.CodexApproval, Approval: approval}
	}
	return view
}

// codexOwnsApprovalScreen reports whether a native overlay is already served
// by the same app-server as the live pane. The screen may still draw an overlay
// after its request was resolved, including approvals queued by child threads.
// Folder trust, hooks review and other terminal-only prompts still use the TUI.
func (n *Node) codexOwnsApprovalScreen(id string, a host.Agent, view screen.CodexScreen, checkpoint uint64) bool {
	native := view.Approval.Native()
	if !codexask.LiveApprovalPane(a) || !native && view.View != screen.CodexComposer {
		return false
	}
	current := n.panes.View().Agent(id)
	if !codexask.LiveApprovalPane(current) || current.PaneID != a.PaneID || current.ForegroundPID != a.ForegroundPID {
		return false
	}
	remote, t, err := n.codexPool.Owner(id)
	if err != nil {
		return false
	}
	if t.Joined() {
		return native
	}
	pane := codexApprovalPane{session: id, pane: a.PaneID, pid: a.ForegroundPID, remote: remote}
	n.cx.mu.Lock()
	defer n.cx.mu.Unlock()
	proofs := n.cx.childApprovalCommands[pane]
	if !native {
		// A composer observed after settlement clears the queue's evidence.
		// A capture already in flight at settlement cannot prove that the
		// terminal has seen the decision.
		for request, proof := range proofs {
			if proof.settled != 0 && proof.settled <= checkpoint {
				delete(proofs, request)
			}
		}
		if len(proofs) == 0 {
			delete(n.cx.childApprovalCommands, pane)
		}
		return false
	}
	command := strings.TrimSpace(unwrapShell(view.Approval.Command))
	for _, proof := range proofs {
		if proof.command == command {
			return true
		}
	}
	return false
}

func (c *codexCards) childApprovalCheckpoint() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.childApprovalSettlements
}

func (c *codexCards) Settle(remote *codexdaemon.Remote, thread, key string) {
	request := codexApprovalRequest{thread, key}
	c.mu.Lock()
	defer c.mu.Unlock()
	for pane, proofs := range c.childApprovalCommands {
		if proof, ok := proofs[request]; pane.remote == remote && ok && proof.settled == 0 {
			c.childApprovalSettlements++
			proof.settled = c.childApprovalSettlements
			proofs[request] = proof
		}
	}
}

func (c *codexCards) Forget(remote *codexdaemon.Remote, session string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for pane := range c.childApprovalCommands {
		if pane.remote == remote && (session == "" || pane.session == session) {
			delete(c.childApprovalCommands, pane)
		}
	}
}

func (cards *codexCards) Note(ctx context.Context, c *codexdaemon.Remote, thread, key, session, paneID string, pid int, command string) {
	pane := codexApprovalPane{session: session, pane: paneID, pid: pid, remote: c}
	request := codexApprovalRequest{thread, key}
	cards.mu.Lock()
	defer cards.mu.Unlock()
	if ctx.Err() != nil {
		return
	}
	if cards.childApprovalCommands == nil {
		cards.childApprovalCommands = map[codexApprovalPane]map[codexApprovalRequest]codexApprovalEvidence{}
	}
	if cards.childApprovalCommands[pane] == nil {
		cards.childApprovalCommands[pane] = map[codexApprovalRequest]codexApprovalEvidence{}
	}
	cards.childApprovalCommands[pane][request] = codexApprovalEvidence{command: command}
}

func (*codexCards) Command(cmd string) string { return nodekit.UnwrapShell(cmd) }
func (*codexCards) PlanID(session, item string) string {
	return nodekit.CodexInteractionID(session, "plan", item, "", "")
}
