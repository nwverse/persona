package node

import (
	"context"
	"log"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/reclaim"
	"github.com/nwverse/persona/server/internal/proto"
)

// Stopped agents are read-only (#4754, docs/integrations/engines.md "Agents run in a terminal"). An agent of a
// terminal engine (herdr, Herdr App, Orca, Tern) that is not running — stopped by Persona (retire.go), closed by the
// user, exited by itself or cut off by a restart — keeps its conversation and its terminal and takes no messages: a
// send to it is refused as agent_stopped with nothing typed, where it used to be resumed (claude --resume, codex
// resume) in a new tab. The one path back is session.start with resume_session_id: the user's Resume, or an explicit
// supervised resume with a known non-user stop cause (#8214). It types into the shell the agent left when it is still there
// (inKeptTerminal), else opens a new tab as before. Left as they were: assistant conversations, sessions of Claude's
// desktop app, of runtimes and of engines that run agents themselves (Paseo, Cindy), and a branch nothing has started
// yet (fork.go), whose first message starts it.

const agentStopped = proto.CodeAgentStopped

// stoppedReason is a stopped agent's read_only_reason (the apps show their own words for it).
const stoppedReason = "Agent 已停止：对话和终端可以看，它不再收消息；要它接着做，在终端页点「恢复」"

// desktopSession: Claude's desktop app names transcript id (a session of its sidebar, archived or not, or one it went
// on from): the app's session, which a message continues as before (claudedesktop_open.go), not a stopped agent. Only
// where the app takes it (claudeDesktopOpens): elsewhere a send is handled as it was before the index was read.
func (n *Node) desktopSession(id string) bool {
	if n.sessionScope != nil || !claudeDesktopOpens {
		return false
	}
	x := desktop.ReadIndex(n.home)
	_, named := x.Visible[id]
	return named || len(x.Earlier[id]) > 0
}

// stoppedRefusal refuses a send to session id's stopped agent: nothing was typed.
func (n *Node) stoppedRefusal(id string) error {
	log.Printf("send %s: the agent has stopped: refused, nothing typed", id)
	return refusal(agentStopped, "这个 Agent 已经停了：对话和终端还在，它不再收消息，这次没有发送。要它接着做，在它的终端页点「恢复」。",
		map[string]any{"delivered": "none"})
}

// freshFork says session id is a branch nothing has started yet (fork.go): its first message starts it. The mark is
// kept in the session's state too (record.View.FreshFork), which outlives a node restart (#23004).
func (n *Node) freshFork(id string) bool {
	n.mu.Lock()
	fresh := n.freshForks[id]
	n.mu.Unlock()
	if fresh || n.state == nil {
		return fresh
	}
	st, ok := n.state.Get(id)
	return ok && st.FreshFork()
}

// forkStarted: session id's branch has run, and is an agent like any other from now on.
func (n *Node) forkStarted(id string) {
	n.mu.Lock()
	delete(n.freshForks, id)
	n.mu.Unlock()
	if n.state != nil {
		n.state.StartFreshFork(id)
	}
}

// markStoppedIn makes a stopped agent's row read-only: it can be read and its terminal opened (the shell it left, or
// Resume when there is none), nothing else.
func (n *Node) markStoppedIn(s *proto.Session, pass *listRound) {
	if s.SourceKind != "" || s.Assistant || s.Capabilities != nil || s.PaneID != "" || s.AgentSurface == "desktop" {
		return
	}
	if s.Status != proto.StatusOffline && s.Status != proto.StatusInterrupted {
		return
	}
	if !n.cli(s.Agent).resumable() {
		return
	}
	if h, _, known := n.runtimes.belongs(s.SessionID); h != nil || known || n.runtimes.unlistedTranscripts()[s.SessionID] {
		return
	}
	kind := s.Host
	if kind == "" {
		kind = n.recordedTerminalHost(s.SessionID)
	}
	if kind == "" {
		kind = n.defaultKind()
	}
	if _, runtime := engineRuntimes[kind]; runtime || n.hosts.Get(kind) == nil {
		return
	}
	if n.isAssistantSessionIn(s.SessionID, pass) || n.runtimeAssistantIn(s.SessionID, pass) || n.freshFork(s.SessionID) {
		return
	}
	n.noteGatewayStop(s)
	s.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: n.stopCause(s.SessionID)}
	s.ReadOnlyReason = stoppedReason
}

// inKeptTerminal has the resume of session id (the user's Resume) run in the shell its agent left behind, when that
// shell is at rest in the session's directory cwd (claude --resume finds a session by its folder); otherwise ctx as
// it was, and the resume opens a new tab. The pane is the user's from then on, as one picked for "Run Agent Here":
// a resume that fails leaves it open.
func (n *Node) inKeptTerminal(ctx context.Context, id, cwd string) context.Context {
	if adoptedPane(ctx) != nil {
		return ctx
	}
	p, ok := n.reclaimer().KeptPane(id) // in the hosts' last snapshots, which every change in the engine refreshes
	if !ok {
		return ctx
	}
	h, ref, err := n.paneHost(p.PaneID)
	if err != nil {
		return ctx
	}
	launch, err := n.launcherFor(n.startKind(ctx))
	if err != nil {
		return ctx
	}
	if lh, ok := launch.(host.Host); !ok || lh.Kind() != h.Kind() {
		return ctx
	}
	f, ok := h.(host.ForegroundNamer)
	if !ok {
		return ctx
	}
	names, err := f.PaneForeground(ctx, ref)
	if err != nil || len(names) == 0 || !reclaim.AllShells(names) {
		return ctx // something else is in front: someone is using it
	}
	if cwd != "" && !keptShellIn(launch, paneDir(p), cwd) {
		return ctx
	}
	log.Printf("resume %s: in the terminal it left (%s)", id, p.PaneID)
	return withAdoptedPane(ctx, &host.Created{SlotID: p.TabID, SpaceID: p.WorkspaceID, Pane: ref}, names)
}

// keptShellIn: a kept shell whose pane is in dir can run the resume of a session of cwd. claude --resume finds a
// session by the folder it runs in, so the shell has to be at rest there, except on Orca, which lists a terminal by
// its worktree and whose start changes to the session's folder itself (orcaHost.Run): there cwd has to be in that
// worktree.
func keptShellIn(launch host.Launcher, dir, cwd string) bool {
	if dir == "" {
		return false
	}
	if _, cds := launch.(*orcaHost); cds {
		return orcahost.IsInsideOrEqual(orcahost.LaunchPath(cwd), orcahost.LaunchPath(dir))
	}
	return filepath.Clean(dir) == filepath.Clean(cwd)
}
