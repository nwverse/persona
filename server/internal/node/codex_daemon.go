package node

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
)

// Codex panes on a shared app-server (docs/integrations/codex.md "Sessions on the daemon"). From 0.163 a plain `codex` runs its thread on
// the shared daemon (<CODEX_HOME>/app-server-control/app-server-control.sock) and its TUI is one client of it; the
// node keeps a connection to every app-server it finds (codex_remote.go). A herdr pane whose thread is loaded on one is
// joined — Persona becomes a second client of that thread, asking it for nothing and changing none of its settings —
// and from then on the thread's questions, approvals and the phone's messages go through the protocol: whoever answers
// first wins, and serverRequest/resolved takes the other side's card away. A pane that is not on one (a launcher with
// -c, a session running in its own process, 0.153 without a daemon, a compatible CLI) keeps the terminal route (codexask.go); so
// does a joined one whose app-server goes away, until it is back.

// CodexExits returns the node's Codex exit-release book, or nil when Codex is uninitialized.
func (n *Node) CodexExits() *codexdaemon.ExitBook {
	if n == nil || n.codexPool == nil {
		return nil
	}
	return n.codexPool.Exits()
}
