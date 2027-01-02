package node

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/metadata"
	"github.com/nwverse/persona/server/internal/proto"
)

// stopRounds and stopWait bound session.stop: each round presses Ctrl+C twice and waits up to stopWait for the agent
// to leave its pane. A working Claude takes a round to interrupt its turn and another to quit (tests shorten them).
var (
	stopRounds = 3
	stopWait   = 2 * time.Second
)

func (n *Node) stops() termflow.Stops {
	state := termflow.NewStopState(switchSessions{n}, n, n, n.state, &n.panes, &n.reportGrants, &n.inventory, n.peer != nil)
	kinds := runtimeowner.EngineKinds()
	engines := make(map[string]string, len(kinds))
	for _, kind := range kinds {
		engines[kind] = runtimeowner.EngineRuntime(kind)
	}
	return termflow.NewStops(n.terminalInput(), state, n.reclaimer(), n, n, n, n, engines, stopRounds, stopWait)
}

func (n *Node) StopAddress(id string) (valid, runtimeID, owned bool) {
	h, _, known := n.runtimes.Belongs(id)
	return validID(id) || n.agyPaneRow(id), runtimeowner.ValidID(id), h != nil || known
}

func (n *Node) ForeignTerminal(id string) bool {
	_, terminalOnly := n.terminalOnly(id)
	return n.externalCodex(id) || terminalOnly
}

func (n *Node) PendingStop(ctx context.Context, id string) error {
	if label, pending := n.pendingRuntimeForStop(id); pending {
		return n.runtimeAway(ctx, label)
	}
	return nil
}

func (n *Node) CheckCompanion(original, id string, after bool) error {
	conversation, ok := agyConversationID(original)
	if !ok || id == original {
		return nil
	}
	if after {
		return n.agyCompanionStopPostQuit(conversation)
	}
	return n.agyCompanionStopRecheck(conversation, id)
}

func (n *Node) SupportsRetire(kind string) bool {
	switch kind {
	case "", "claude", "codex", traexAgent, agyAgent:
		return true
	}
	return false
}

func (n *Node) PrepareQuit(ctx context.Context, id, pane string, fresh bool) (string, int) {
	a, ok := n.agent(id)
	if !ok || a.PaneID != pane || a.Agent != "codex" || fresh {
		return "", 0
	}
	if !n.codexPool.InterruptActiveTurn(ctx, id) && (a.AgentStatus == proto.StatusWorking || a.AgentStatus == proto.StatusBlocked) {
		return a.Agent, 2
	}
	return a.Agent, 1
}

// RetireDialogOpen reads a reporting pane directly between background reads.
func (n *Node) RetireDialogOpen(ctx context.Context, id string, a host.Agent) bool {
	if a.OSC7501 != nil && a.OSC7501.Authoritative {
		return n.dialogShown(ctx, a.PaneID)
	}
	return n.dialogOn(id, a.PaneID) != ""
}

func (n *Node) CurrentSessionActivity(id string, a host.Agent) (rev int64, updatedAt time.Time, hasTranscript bool) {
	if p := n.TranscriptPath(id); p != "" {
		if st, err := os.Stat(p); err == nil {
			m := n.metadata().Read(p, st)
			rev = st.Size()
			updatedAt = metadata.LastUsed(m, st)
			hasTranscript = true
		}
	}
	if a.Agent == traexAgent {
		if t, ok := n.traexThread(id); ok {
			if u := t.Updated(); !u.IsZero() && (updatedAt.IsZero() || u.After(updatedAt)) {
				updatedAt = u
			}
		}
	}
	return rev, updatedAt, hasTranscript
}

// ResolveStopRuntime probes connected Antigravity runtimes for an unlisted companion session ID (agy-<uuid>, which can
// drop off runtime.sessions past maxSessions=80) when this machine has no local terminal pane, presence lock, or active
// start holding it. If the runtime owns it, runtimeFor claims it so resolveAgyCompanionStop/stoppable classify it as
// no_terminal / not_retirable instead of not_found; if the owning-prefix runtime confirms it does not exist, that typed
// not_found error (with confirmed_missing=true) is returned (#16410, #16231).
func (n *Node) ResolveStopRuntime(ctx context.Context, id string) error {
	conversation, ok := agyConversationID(id)
	if !ok {
		return nil
	}
	if h, _, known := n.runtimes.Belongs(id); h != nil || known {
		return nil
	}
	if n.hasOwnSession(id) || n.agyPaneRow(id) ||
		n.isAssistantSession(id) || n.runtimeAssistant(id) || n.externalCodex(id) || n.switching().UnderWay(id) {
		return nil
	}
	if n.sessionLaunch.Starting(id) {
		return nil
	}
	if _, _, held := n.agyOpenIn(id); held || n.agyHasRawPaneAttribution(conversation) {
		return nil
	}
	switch agyPresenceLockProbe(filepath.Join(n.agyRootFor(conversation), "presence", conversation+".lock")) {
	case agyLockHeld, agyLockUnknown:
		return nil
	}
	_, err := n.runtimeFor(ctx, "session.interrupt", id)
	return err
}

func (n *Node) RefreshPaneStrict(ctx context.Context, pane string) error {
	h, _, err := n.paneHost(pane)
	if err != nil {
		return err
	}
	return n.refreshHostForPaneStrict(ctx, h, pane)
}

// agyPaneRow: id is the pane-derived row (otherSession) of an agy herdr is running now. agy rows never carry a
// session id of the hex form validID accepts, so without this an agy Agent could not be stopped or retired (#11087).
func (n *Node) agyPaneRow(id string) bool {
	a, ok := n.agent(id)
	return ok && a.Agent == agyAgent && a.PaneID != "" && id == otherSession(a)
}

// pendingRuntimeForStop reports whether a runtime matching id's "<runtime>-" prefix is still starting up or has
// connected without pushing its initial runtime.sessions list yet, so stop fails closed with runtime_away instead
// of assuming the session is already gone.
func (n *Node) pendingRuntimeForStop(id string) (string, bool) {
	isDesktop := runtimeowner.IsAgyDesktopSessionID(id)
	if n.runtimes != nil {
		if isDesktop && n.runtimes.HasPreHelloConn() {
			return agyDesktopRuntimeID, true
		}
		if label, pending := n.runtimes.UnlistedRuntimeByPrefix(id); pending {
			return label, true
		}
		if !isDesktop && n.runtimes.HasListedRuntimePrefix(id) {
			return "", false
		}
	}
	if rtID, pending := n.pendingAutoCompanionRuntime(id); pending {
		return rtID, true
	}
	return "", false
}
