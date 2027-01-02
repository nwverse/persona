package node

import (
	"cmp"
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	termflow "github.com/nwverse/persona/server/internal/node/sessionexec/terminal"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/metadata"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// hostTextSlack: the transcript's words this long after the host's record of the answer still belong to that turn.
const hostTextSlack = 10 * time.Minute

func (n *Node) hostNoticesIn(id string, s *proto.Session, a host.Agent, pass *listRound) {
	if a.Failure == "" && a.AttentionAt.IsZero() {
		return
	}
	var promptAt time.Time
	if p := n.transcriptPathIn(id, pass); p != "" {
		if st, err := pass.files().Stat(p); err == nil {
			promptAt = n.metadata().Read(p, st).Tail().LastPromptAt
		}
	}
	if a.Failure != "" && (a.FailureAt.IsZero() || !promptAt.After(a.FailureAt)) {
		s.FailureReason = a.Failure
	}
	if !a.AttentionAt.IsZero() && promptAt.After(a.AttentionAt) && s.Status == proto.StatusBlocked {
		s.Status = a.TurnStatus
	}
}

// livePaneRow builds r.s, the row of one live pane. The order of the steps is the list's; what a step says is its CLI's.
func (n *Node) livePaneRow(ctx context.Context, r *listedPane) {
	id, a, s, pass, now := r.id, &r.a, &r.s, r.pass, r.now
	s.Cwd = n.reportedAgentCwd(ctx, id, *a)
	if !r.steps.status() {
		return
	}
	*s = proto.Session{
		SessionID: id, Cwd: s.Cwd, Status: a.AgentStatus, PaneID: a.PaneID, TabID: a.TabID,
		WorkspaceID: a.WorkspaceID, AgentName: a.Name, Title: a.Title, Agent: a.Agent,
		ExternalURL: a.ExternalURL, Chat: a.Chat, Topic: a.Topic, Dispatched: a.Dispatched,
	}
	if transcript.IsStartScriptTitle(s.Title) {
		s.Title = ""
	}
	if r.pane.Kind == host.Botmux { // messages go through it, on no route of the CLI's
		if h := n.botmuxHost(); h != nil {
			s.SetBotmuxExternalTrigger(h.ExternalTriggerNotice())
			h.RefreshCapsAsync(r.pane.ID)
		}
	}
	if !r.steps.identify() {
		return
	}
	n.placeIn(s, *a)
	s.Ports = n.ports.PanePorts(a.PaneID)
	if !r.steps.placed() {
		return
	}
	n.hostNoticesIn(id, s, *a, pass)
	if !r.steps.readable() {
		return
	}
	n.mu.Lock()
	if n.settings.Driving(id) && s.Status == proto.StatusBlocked {
		s.Status = proto.StatusIdle
	}
	n.mu.Unlock()
	// Seed before runtime controls: a nil native row implies full terminal access, including keys.
	if h := n.hosts.Get(r.pane.Kind); h != nil && !termflow.DrivesScreen(h) {
		s.Capabilities = &proto.SessionCapabilities{
			Read: true, Send: !r.parked, Terminal: false, Modes: proto.CanModes(false), Model: proto.Bool(false),
			Rewind: proto.Bool(false), RewindCode: proto.Bool(false),
		}
	} else if r.parked { // shown in its tab, picked from in its terminal (claudebg.go)
		s.Capabilities, s.ReadOnlyReason = &proto.SessionCapabilities{Read: true, Terminal: true}, claudeAgentsList
	}
	if s.Status == proto.StatusBlocked { // only while it still waits (not once the phone drives it)
		s.AttentionReason = a.Attention
	}
	rested := s.Status
	if why := n.opening().Reason(id, s.Status); why != "" { // its first message did not go in (firstprompt.go)
		s.Status, s.AttentionReason = proto.StatusBlocked, why
	}
	if !r.parked && !n.isDriving(id) {
		if head := r.steps.dialog(rested); head != "" {
			s.Status, s.AttentionReason = proto.StatusBlocked, head
		}
	}
	// An allow its Claude did not take: the dialog it left holds the terminal, whatever herdr says (allowwatch.go).
	if head := n.AllowDialog(id); head != "" && !r.parked && !n.isDriving(id) {
		s.Status, s.AttentionReason = proto.StatusBlocked, head
	}
	r.steps.settled()
	r.readTranscript()
	// A live CLI that worked with no transcript found: once it has for long, its page says so (transcript_missing.go).
	n.listPolicy.ObserveTranscript(id, !r.parked && r.path == "" && r.cli.owesTranscript(a.AgentStatus), now)
	if !r.steps.readable() {
		return
	}
	r.steps.modes()
	blockedSince := n.noteBlockedAt(id, s.Status == proto.StatusBlocked, now)
	if r.pane.Kind != host.Botmux && s.Status == proto.StatusBlocked && r.steps.workingOverBlocked(ctx, blockedSince) {
		s.Status, s.AttentionReason = proto.StatusWorking, ""
	}
	// The host's record of the answer (botmux's reply in the topic), unless the transcript has words well after it:
	// the session went on outside the host (a `claude --resume` in a terminal). Text written in the same turn
	// right after the reply (the sentinel, a closing line) comes within minutes.
	if words := transcript.WithoutBotmuxSentinel(a.LastText); words != "" && (a.LastTextAt.IsZero() || !r.meta.Tail().LastTextAt.After(a.LastTextAt.Add(hostTextSlack))) {
		s.LastText = metadata.Snippet(words)
		// A message to the agent after the host's answer answered its question (#5096); a host that gives no time
		// for its answer is taken as the latest word.
		if !a.LastTextAt.IsZero() && r.meta.Tail().LastPromptAt.After(a.LastTextAt) {
			s.Asks = ""
		} else {
			s.Asks = closeout.AskOf(words)
		}
		s.AsksRead = true
	}
	r.steps.merge()
	if n.CodexBlocked(id) {
		markCodexConflict(s)
	}
	if !s.Assistant && (s.Status == proto.StatusDone || s.Status == proto.StatusIdle) && r.steps.archived() {
		runtimeextras.SettleDownstreamArchived(s)
	}
	n.decorateIn(s, pass)
	r.steps.decorated()
	if !r.parked {
		n.terminalModelQueueRow(s)
	}
}

// readTranscript puts on the row what its transcript says, when the node has one.
func (r *listedPane) readTranscript() {
	n, id, s := r.n, r.id, &r.s
	p := n.transcriptPathIn(id, r.pass)
	if p == "" {
		return
	}
	st, err := r.pass.files().Stat(p)
	if err != nil {
		return
	}
	m := n.metadata().Read(p, st)
	r.path, r.meta = p, m
	if sp := identity.SpaceAt(m.Tail().Cwd); sp != "" {
		s.Space = sp
	}
	title, model := r.steps.said(m)
	if title != "" {
		s.Title = title
	}
	if s.Title == "" || s.Title == "Claude Code" && !m.Tail().TitleManual {
		s.Title = ""
		metadata.Untitled(s, m)
	}
	s.Model, s.LastText, s.UpdatedAt, s.Rev = model, metadata.Snippet(m.Tail().LastText), metadata.LastUsed(m, st), st.Size()
	s.AgentSurface = m.Tail().Surface
	s.Asks, s.AsksRead = m.Tail().Asks, true // the list's last_text is only the reply's start (#5096)
	m.Failure().Set(s)
	m.PutActivity(s)
	n.setSessionContext(s, m)
	s.ModelFallback = m.Tail().ModelFallback
	s.WokeByTask = m.Tail().Wake
	s.SetGoalTurn(m.Tail().GoalTurn)
	if s.Status == proto.StatusWorking || s.Status == proto.StatusBlocked {
		s.Queued = m.Tail().Queue // an idle agent has taken everything; stale entries are from outside the tail
	}
	// Background shells keep running after the turn ends; background subagents are listed as subagents.
	n.setBackground(s, m)
	n.backgroundWatch.Settle(s, n.backgroundClaudes) // background waiting and stall (#6045, #13744)
	s.Loop, s.Goal, s.Plan = m.Loop(), m.Goal(), m.Plan()
	s.Subagents = n.subagentsInPass(id, r.pass.files())
	if m.Tail().AgentIntroduced {
		s.SetAgentIntroduced(true)
	}
	n.orcaHeads.Note(id, m.Tail().First, p, func(path string) (string, bool) { return runtimereg.ForkedFrom(path, validID) }) // a worker Orca dispatched (orcaworkers.go)
}

func (n *Node) claudeTranscriptOpen(id, path string, pass *listRound) bool {
	p := cmp.Or(path, n.transcriptPathIn(id, pass))
	st, err := pass.files().Stat(p)
	return p != "" && err == nil && n.metadata().Read(p, st).ClaudeTurnOpen()
}

// decorateIn puts on a row what the node keeps of its session (pass nil: every lookup is fresh).
