package node

import (
	claudedesktop "github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/workspace/gitops"
	"github.com/nwverse/persona/server/internal/proto"
)

func (p *listedPanes) LinkParents(out []proto.Session) map[string]string {
	p.n.linkCodexSidesIn(out, p.pass.rolloutFacts())
	return p.runtimeIDs
}
func (p *listedPanes) Show(s *proto.Session, earlier bool) bool {
	n, pass := p.n, p.pass
	own := func() ownPersona { return pass.ownPersona(n) } // asked only for a row in an assistant's directory (#22961)
	if !s.Assistant && s.PaneID != "" && s.Status != proto.StatusOffline && s.Status != proto.StatusInterrupted {
		n.observedRunning(s.SessionID)
		n.noteGatewayRunning(s)
	}
	if earlier || !n.sessionSourceVisible(s, own) {
		return false
	}
	if sess := n.paneHerdrSession(s.PaneID); n.herdrSessionBlocked(sess) && !n.isAssistantSessionIn(s.SessionID, pass) && !n.listPolicy.KeepHas(s.SessionID) {
		n.noteHerdrSessionID(s.SessionID, sess)
		return false
	}
	if n.listBlockedIn(s.SessionID, s.Cwd, pass) {
		return false
	}
	if s.Status == proto.StatusWorking {
		n.cli(s.Agent).toolLoop(s, pass)
	}

	return true
}
func (p *listedPanes) Workspace(s *proto.Session, gitMemo *gitops.PassMemo) {
	n, pass, agents := p.n, p.pass, p.agents
	if !pass.codexFacts().rowUnavailable(s.SessionID) {
		_, live := agents[s.SessionID]
		n.enrichListedWorkspace(s, live, func() {
			gitMemo.Fill(s, n.sessionWorkspaceCwd) // workspace cwd + git place memoized per pass
			// Only a live pane agent can carry a stale start cwd: its row Cwd is the shell's directory, while a Bash
			// `cd` moves the transcript's latest cwd. Offline/transcript/runtime rows already carry their latest cwd
			// (#2368), so they need no current_* pass and must not pay a transcript lookup per row.
			if a, live := agents[s.SessionID]; live {
				gitops.FillCurrentGitPlace(s, n.currentCwdForRow(s, a, pass)) // where the agent works now (#26986)
			}
		})
		s.CanFork = n.forkableIn(*s, pass) // "Branch to New Chat" (fork.go)
		if !s.CanFork && s.SourceKind == proto.SourceRuntime {
			runtimeextras.ClearForkCap(s)
		}
		n.claudeTakeoverRow(s)
	}

}
func (p *listedPanes) FinishLive(out []proto.Session) (claudedesktop.Listing, func() map[string]bool) {
	p.n.finishAgyRows(out, p.conversations, p.runtimeIDs, p.now, p.pass)
	return (claudeCLI{plainCLI{p.n}}).Offline().Desktop(), p.n.alwaysListed
}
func (n *Node) DesktopArchived(s *proto.Session) bool {
	return n.cli(s.Agent).desktopArchived(s.SessionID)
}
func (p *listedPanes) FinishInventory(out []proto.Session, listing claudedesktop.Listing) {
	n, pass, agents, agyRuntimeIDs, now := p.n, p.pass, p.agents, p.runtimeIDs, p.now
	if len(out) == 0 {
		n.foregroundStall.Observe(nil, now, nil)
		return
	}
	// Orca's workers as their coordinator's children (orcaworkers.go, #25242).
	orcahost.LinkWorkers(out, agents, n.runtimeHost.OrcaChatSessions(), func(s *proto.Session) (string, bool) { return n.orcaDispatchedRow(s, agyRuntimeIDs) })
	linkHostChildren(out, agents)                                                                                                                 // herdr's sub-agent terminals under the pane that started them
	orca.MarkBots(out, orca.NewChats(orcaBookPath, n.codexPool.Inventory, codexhome.SourceID), n.runtimeHost.OrcaBotHomes(), n.claudeDirsOwner()) // whose chats they are (#16891)
	listing.Place(out, n.home, physicalRoot)                                                                                                      // and in their projects (#8521)
	n.joinFolderSpaces(out, agents)                                                                                                               // one folder, one space, whichever app placed a session there (folderspace.go)
	if n.peer != nil {
		n.checkpoints.NoteEnds(checkpointPort{n: n}, n.logf, out)
	}
	var unavailable map[string]bool
	if facts := pass.codexFacts(); facts != nil {
		unavailable = facts.unavailable
	}
	n.codexPool.SavePaneRows(out, agents, unavailable)
	n.routes().AttachSessionRoutes(out, agents)
	if probe := n.foregroundStall.Observe(out, now, func(s *proto.Session) bool {
		return foregroundStallHostExcluded(s) ||
			pass.codexFacts().rowUnavailable(s.SessionID) || n.WaitsForInput(s.SessionID)
	}); probe != nil {
		go n.captureForegroundStall(probe)
	}
}
