package node

import (
	"cmp"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agysubagent"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/resident/sessionlist"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/metadata"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Node) decorateIn(s *proto.Session, pass *listRound) {
	s.AlsoOpenIn = n.owners.AlsoOpenIn(s.SessionID) // live in another host too (sessionlist/ownership.go)
	if s.PaneID != "" && s.Host == "" {
		s.Host = host.ParsePane(s.PaneID).Kind // the host it runs in (#2576)
	}
	st, hasState := n.decorateState(s, true)
	if hasState {
		s.Compaction = st.Compaction()
		s.SetEngineHistory(st.EngineHistory()) // sessionexec/switchflow/move.go
	}
	pc, _ := n.ccPlugins.Compaction(s.SessionID)
	n.flow.Turns().ApplyIdleCompaction(s, pc.Started, pc.Pid, pc.ProcStart, peer.PluginCompactionTTL, func() { n.ccPlugins.EndCompaction(s.SessionID, pc.Pid) }, func() bool { return n.claudeTranscriptOpen(s.SessionID, "", pass) }, processAlive, time.Now())
	n.processes.ShowMark(n.recoveryRecords(), s) // node-owned recovery marker, and the shipped fallback-card projection (#7824)
	n.processes.DecorateExitError(s)
	if hasState && st.TaskExecution() {
		nodeassistant.ClassifyTaskTurnFailure(s)
	}
	s.SetPendingChanges(n.switching().Waits(s, st, hasState))
	if s.Launcher == "" {
		s.Launcher = n.inferLauncher(s.SessionID)
	}
	n.setTerminalQuotaScope(s)
	n.normalizeSessionRowModel(s) // keep the echoed model for display, clearing stand-in markers ("<synthetic>")
	if s.ContextTokens > 0 && s.Launcher != "" && s.ModelFallback == nil {
		n.cli(s.Agent).fillWindow(s, pass.agyFacts())
	}
	n.addContextInventory(s, pass)
	if s.Title == "" && s.HerdrTabName() == "" {
		s.Title = filepath.Base(s.Cwd)
	}
	s.BypassAvailable = n.cli(s.Agent).canBypass(s, pass)
	if !s.AgentIntroduced() && s.IsAgentIntroduced() {
		s.SetAgentIntroduced(true)
	}
	n.terminalEdits().ProjectPermission(s)
	n.switching().RestartRow(s)
	n.ultraSwitches().Row(s, ultracodePort{n, pass})
	n.terminalEdits().WakeEffortChange(s)
	n.assistantRewindCaps(s, st, pass)
}

// decorateState restores metadata recorded when Persona started the session.
func (n *Node) decorateState(s *proto.Session, managesModel bool) (record.View, bool) {
	// A launcher describes the current process, even on a same-ID external resume.
	s.StartedByPersona = n.publisher().StartedByPersona(s)
	st, ok := n.state.PersonaStart(s.SessionID)
	if ok {
		s.Launcher = st.Launcher()
		if st.InheritedTitle() != "" && !s.TitleManual && s.TitleSource != proto.TitleSourceManual {
			s.Title, s.TitleManual, s.TitleSource = st.InheritedTitle(), true, proto.TitleSourceManual
		}
		s.SetCreationID(cmp.Or(st.TodoCreationID(), record.LegacyTodoCreationID(st.CreationID())))
		s.OffLauncher = n.OffLauncher(s.SessionID) // its claude not started by Persona's command (offlauncher.go)
		if st.TaskExecution() {
			nodeassistant.ClassifyTaskTurnFailure(s)
		}
		if managesModel {
			// the model last asked for: a pick made in the app since it started (a switch, a launcher switch's model),
			// else the start's, never what a gateway's replies report (the apps' model pill names this one, #26534)
			model := cmp.Or(n.pickedModel(s.SessionID), st.Model())
			s.RequestedModel = &model
		}
		if sp := identity.SpaceAt(st.Cwd()); sp != "" {
			s.Space = sp
		}
		n.restoreSessionCwd(s, st)
		if st.IsSubagent() && !s.Assistant {
			sessionlist.ApplySubagentState(n.MachineID, s, st.ParentSessionID(), st.ParentMachineID(), st.SubagentOrigin())
		}
		n.cli(s.Agent).restored(s, st)
	} else if managesModel && n.state != nil {
		if raw, exists := n.state.Get(s.SessionID); exists && raw.ExternalResume() && raw.Launcher() == "" {
			if model := cmp.Or(n.pickedModel(s.SessionID), raw.Model()); model != "" {
				s.RequestedModel = &model
			}
		}
	}
	return st, ok
}

// An assistant row without a pane uses its recorded directory across a cd
// (#2368). A backend Orca pane always uses its observed directory.
func (n *Node) restoreSessionCwd(s *proto.Session, st record.View) {
	needsObservedCwd := st.OrcaBackendWorkspace() && host.ParsePane(s.PaneID).Kind == host.Orca
	if !needsObservedCwd && (s.Cwd == "" || s.PaneID == "" && identity.IsAssistantDir(st.Cwd())) && !n.unlistedAssistantDir(st.Cwd()) {
		s.Cwd = st.Cwd()
	}
}

func (n *Node) listBlockedIn(sid, cwd string, pass *listRound) bool {
	if n.herdrSessionIDBlocked(sid) {
		return true
	}
	return cwd != "" && n.claudeDirsOwner().CwdBlocked(cwd) && !n.isAssistantSessionIn(sid, pass) && !n.listPolicy.KeepHas(sid)
}

// Keep the start response and later inventory snapshots in step with the owning daemon.
func (n *Node) codexPaneControls(s *proto.Session, rollout metadata.Meta) {
	id := s.SessionID
	owner, ownerThread, ownerErr := n.codexPool.Owner(id)
	if ownerErr == nil {
		ownerThread.Checklist().Apply(s, rollout.CodexPlanAt())
		if ownerThread.Model() != "" {
			s.Model = ownerThread.Model()
		}
	}
	n.codexRewindRow(id, s)
	// Send now reconciles through a ready app-server route (steer + queue removal, #21867).
	// Rows without one leave the pointer nil so the Web agent fallback still offers the action
	// and the node answers send_now_unsupported honestly.
	if ownerErr == nil && owner != nil && owner.Connected() && ownerThread.ID() != "" && !ownerThread.Archived() && s.Capabilities != nil {
		s.Capabilities.QueueSendNow = proto.Bool(true)
		// Project the app-server persistent queue (warmed by queue/add and thread/queue/changed)
		// so Web renders queued rows and Send now on the default terminal route too (#21867).
		owner.ProjectQueue(s, ownerThread)
	}
	if withdrawn := n.withdrawnQueuedIDs(id); len(withdrawn) > 0 {
		s.SetWithdrawnQueuedIDs(withdrawn)
	}
	if c, thread, driven := n.codexPool.EffortThread(id); driven {
		s.Model = n.codexPool.ModelNow(id, c, thread, s.Model)
		s.Capabilities.Model = proto.Bool(true)
	}
	n.codexEffortRow(id, &s.Efforts, &s.Effort, rollout)         // joined on its app-server: its effort (codex_effort.go)
	n.terminalModes().TerminalRow(id, s, terminalFacts(rollout)) // on the terminal route: typed /model (codex_terminal_modes.go)
	n.codexPool.SpeedRow(s)
	if s.ServiceTier == "" {
		s.ServiceTier = rollout.Tail().Speed.Tier
	}
}

func (n *Node) agyRuntimeSubagentStopped(s *proto.Session, conversation string) bool {
	h := n.runtimes.OwnerOf(s.SessionID)
	localAgy := localAgyCompactionRuntime(h)
	var active, known, lockFreeOrMissing bool
	if localAgy && !agyStopped(s.Status) && !s.Starting && !isAgyDesktopRow(*s) {
		active, known = h.ACPActive(s.SessionID)
		if known && !active {
			root := h.AgyDataDir()
			if !agyHasConversation(root, conversation) {
				root = n.agyRootKnownFor(conversation)
			}
			lock := agyPresenceLockProbe(filepath.Join(root, "presence", conversation+".lock"))
			lockFreeOrMissing = lock == agyLockFree || lock == agyLockMissing
		}
	}
	return agysubagent.ShouldMarkStopped(agyStopped(s.Status), s.Starting, isAgyDesktopRow(*s), localAgy, known, active, lockFreeOrMissing)
}
