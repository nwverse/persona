package node

import (
	"github.com/nwverse/persona/server/internal/node/sessionexec"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/codexqueue"
)

const (
	codexDesktopUnavailableKey  = "codex-desktop.control_unavailable"
	codexDesktopQueuePausedKey  = "codex-desktop.queue_paused_after_interrupt"
	codexDesktopRecoverableKey  = "codex-desktop.recoverable_resume_or_continue"
	codexDesktopContinueOnlyKey = "codex-desktop.recoverable_continue_only"
)

func readCodexOriginIn(path string, pass *codexRound) codexdesktop.Origin {
	return codexdesktop.ReadOrigin(path, pass.rolloutFacts().files().stat)
}

// codexThreadOriginIn is where src's thread came from: its rollout's first line, or, once the App moved the rollout into
// its database and deleted it, the database row (appdb.Thread.origin, #8191). Without either it says nothing.
func codexThreadOriginIn(src codexdaemon.Source, pass *codexRound) codexdesktop.Origin {
	if t, ok := codexAppThreadOfIn(src, pass.rolloutFacts()); ok {
		return codexdesktop.AppRowOrigin(t)
	}
	return readCodexOriginIn(src.Path(), pass)
}

// codexAppOriginIn reports whether src is a user-facing Codex App thread (not exec, subagent, or guardian review).
func codexAppOriginIn(src codexdaemon.Source, pass *codexRound) bool {
	return codexThreadOriginIn(src, pass).OfApp()
}

// desktopOriginThread: use the usual desktop safeguards for a desktop origin or an ambiguous stamp
// corroborated by the same home's sidebar.
func desktopOriginThread(o codexdesktop.Origin, src codexdaemon.Source, pass *codexRound) bool {
	return o.Desktop() || o.SharedStamp() && pass.appState(src.Home()).Listed(src.Thread())
}

// Chat supplies the same list-round observations to the App driver and remote routing.
func (pass *codexRound) Chat(src codexdaemon.Source) bool {
	if src.Path() == "" {
		row, ok := codexAppThreadOfIn(src, pass.rolloutFacts())
		return codexdesktop.ChatFromDatabase(row, ok)
	}
	o := readCodexOriginIn(src.Path(), pass)
	db, ok := pass.rolloutFacts().appThreads(src.Home())[src.Thread()]
	return o.Chat(pass.appState(src.Home()).Listed(src.Thread()), db, ok)
}

func (n *Node) Queued(src codexdesktop.Source, clientID string) {
	n.noteCodexQueued(n.codexPool.SessionIDFor(src.Home(), src.Thread()), src.Home(), src.Thread(), clientID, codexqueue.SourceSQLite)
}

// Undelivered replaces the receipt the sender was given: an accepted send's own result never changes.
func (n *Node) Undelivered(src codexdesktop.Source, clientID string, err, answer error) {
	id := n.codexPool.PublicID(src.Home(), src.Thread())
	n.logf("codex app %s: held message %s delivery failed: %v", id, clientID, err)
	if clientID == "" {
		return
	}
	n.execution().Deliveries().Replace(clientID, answer)
	if _, ok := n.echoes.Record(id, clientID); ok && !sessionexec.MaybeDelivered(err) {
		n.echoes.Forget(id, clientID)
	}
}
