package reclaim

import (
	"context"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/proto"
)

// An Orca close uses the original incarnation on each read. Display lookups
// can follow a replacement terminal, which is never safe for a close.
type orcaTerminal interface {
	host.Host
	CloseRuntime() *orcahost.Host
	InspectShell(context.Context, recordwire.OrcaTerminal, int) (orca.Shell, bool)
	PaneProcessesNow(string) ([]orca.Proc, error)
}

// OrcaOwner identifies the original terminal process from its session receipt.
func OrcaOwner(o recordwire.OrcaTerminal) orca.TerminalOwner {
	return orca.NewTerminalOwner(o.Pane, o.Workspace, o.Handle, o.Incarnation, o.RootPID, o.RootStart, string(o.TaskID), o.TaskToken)
}

func orcaCloseTarget(h orcaTerminal, ctx context.Context, pane string, owner *recordwire.OrcaTerminal, task bool) (orcahost.CloseTerminal, error) {
	var expected orcahost.CloseTerminal
	if owner != nil && owner.Pane == pane {
		expected = orcahost.CloseTerminal{Handle: owner.Handle, IncarnationID: owner.Incarnation, WorktreeID: owner.Workspace}
	}
	return h.CloseRuntime().CloseTarget(ctx, pane, expected, task, orca.TerminalChangedRefusal)
}

// stoppedOrcaShell checks local rebinding after the engine and process reads.
// The caller holds the session's recovery lock when closing.
func (n Flow) stoppedOrcaShell(id, pane string, owner *recordwire.OrcaTerminal) bool {
	st, ok := n.state.Get(id)
	if !ok || st.Pane() != pane || st.OrcaTerminal() == nil || *st.OrcaTerminal() != *owner ||
		st.PendingSwitch() != nil || n.switches.UnderWay(id) || n.sessions.TerminalAssistant(id, false) {
		return false
	}
	if n.starts.Starting(id) {
		return false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	v := n.panes.View()
	for sid, a := range v.Agents() {
		if sid == id || a.PaneID == pane {
			return false
		}
	}
	kept := n.kept.Kept(pane)
	return (v.Session(pane) == "" || v.Session(pane) == id) && !kept && v.Wait(pane) == nil &&
		!n.settings.Driving(id) && n.terms.Of(id) == nil && n.terms.Of(n.prefix+pane) == nil
}

func (n Flow) orcaStoppedTarget(ctx context.Context, h orcaTerminal, id, pane string, st record.View) (orcahost.CloseTerminal, orca.Shell, error) {
	if st.OrcaTerminal() == nil || !n.stoppedOrcaShell(id, pane, st.OrcaTerminal()) {
		return orcahost.CloseTerminal{}, orca.Shell{}, orca.TerminalChangedRefusal()
	}
	t, err := orcaCloseTarget(h, ctx, pane, st.OrcaTerminal(), false)
	if err != nil || t.Handle == "" {
		return t, orca.Shell{}, err
	}
	// Read the exact incarnation: unlike terminal display, a close must
	// never retry inspection through a replacement pane handle.
	pid, idle := h.CloseRuntime().IdleShellPID(ctx, t)
	if !idle {
		return orcahost.CloseTerminal{}, orca.Shell{}, orca.TerminalChangedRefusal()
	}
	shell, ok := h.InspectShell(ctx, *st.OrcaTerminal(), 0)
	if !ok || !orca.ShellMatchesClose(shell.PID(), shell.Cwd(), pid, st.Cwd()) || !n.stoppedOrcaShell(id, pane, st.OrcaTerminal()) {
		return orcahost.CloseTerminal{}, orca.Shell{}, orca.TerminalChangedRefusal()
	}
	return t, shell, nil
}

// closeStoppedOrca rechecks the original shell and placement after authorization.
// Use terminal.close (one pane), so a newly split sibling cannot be closed too.
func (n Flow) closeStoppedOrca(ctx context.Context, h orcaTerminal, id, pane string, st record.View, before func() error) (bool, error) {
	t, shell, err := n.orcaStoppedTarget(ctx, h, id, pane, st)
	if err != nil || t.Handle == "" {
		return false, err
	}
	if before != nil {
		if err := before(); err != nil {
			return false, err
		}
	}
	after, current, err := n.orcaStoppedTarget(ctx, h, id, pane, st)
	if err != nil || after.Handle == "" {
		return false, err
	}
	if shell != current || n.hosts.Get(host.Orca) != h {
		return false, orca.TerminalChangedRefusal()
	}
	err = h.CloseRuntime().CloseVerified(ctx, after)
	return err == nil, orcahost.RuntimeError(err)
}

type orcaTaskProcess struct {
	terminal orcahost.CloseTerminal
	owner    recordwire.OrcaTerminal
	agent    host.Agent
	pid      int
	start    string
}

func (n task) orcaTaskAgent(ctx context.Context, h orcaTerminal, target devicewire.TaskTerminal, closing bool) orcaTaskProcess {
	st, ok := n.flow.state.Get(target.SessionID)
	o := st.OrcaTerminal()
	if !ok || o == nil || st.Pane() != target.PaneID || o.TaskToken != target.Token {
		return orcaTaskProcess{}
	}
	t, err := orcaCloseTarget(h, ctx, target.PaneID, o, closing)
	if err != nil || t.Handle == "" || t.TabID != target.TabID || t.WorktreeID != target.WorkspaceID {
		return orcaTaskProcess{}
	}
	ps, err := h.PaneProcessesNow(t.PaneKey())
	if err != nil || len(ps) != 1 || ps[0].Pid() <= 0 {
		return orcaTaskProcess{}
	}
	p := ps[0]
	a, live := n.flow.panes.View().AgentOK(target.SessionID)
	if !live || a.PaneID != target.PaneID || a.Agent != p.Agent() || a.Attention != "" ||
		(a.Agent != "claude" && a.Agent != "codex") || a.Agent == "claude" && n.work.SessionOfPID(target.PaneID, p.Pid()) != target.SessionID {
		return orcaTaskProcess{}
	}
	return orcaTaskProcess{terminal: t, owner: *o, agent: a, pid: p.Pid(), start: procinfo.StartMark(p.Pid())}
}

func (n task) closeOrcaTaskTerminal(ctx context.Context, h orcaTerminal, target devicewire.TaskTerminal, authorize func() bool) string {
	const skipped = devicewire.TaskTerminalSkipped
	first := n.orcaTaskAgent(ctx, h, target, true)
	if first.pid != target.PID || first.start != target.Process || !n.taskTerminalAtRest(ctx, target, first.agent) {
		return skipped
	}
	original, ok := inspectOrcaTaskProcess(h, ctx, first)
	if !ok || !authorize() {
		return skipped
	}
	// Recheck work, live bindings and the direct layout after authorization.
	if err := n.flow.inventory.RefreshHostInventory(ctx, false, h); err != nil || !n.taskTerminalAtRest(ctx, target, first.agent) {
		return skipped
	}
	last := n.orcaTaskAgent(ctx, h, target, true)
	if last.pid != target.PID || last.start != target.Process || last.owner != first.owner {
		return skipped
	}
	current, ok := inspectOrcaTaskProcess(h, ctx, last)
	if !ok || current != original || procinfo.StartMark(last.pid) != last.start ||
		n.flow.hosts.Get(host.Orca) != h || !n.taskTerminalLocallyIdle(target, last.agent) {
		return skipped
	}
	if err := h.CloseRuntime().CloseVerified(ctx, last.terminal); err != nil {
		if orcahost.RuntimeReplied(err) {
			return skipped
		}
		return devicewire.TaskTerminalPending
	}
	n.flow.state.Stopped(target.SessionID, proto.StopTaskCompleted)
	n.flow.announce.NotifySessions()
	return devicewire.TaskTerminalClosed
}

// A live task cannot have an idle shell in front. Require Orca to identify
// the expected foreground Agent, then verify its process tree independently.
func inspectOrcaTaskProcess(h orcaTerminal, ctx context.Context, task orcaTaskProcess) (orca.Shell, bool) {
	pid, foreground := h.CloseRuntime().ForegroundShellPID(ctx, task.terminal)
	if !orca.TaskForegroundMatches(foreground, task.agent.Agent) {
		return orca.Shell{}, false
	}
	shell, ok := h.InspectShell(ctx, task.owner, task.pid)
	return shell, ok && pid > 0 && pid == shell.PID()
}

func (n Flow) CloseStoppedOrcaTaskTab(ctx context.Context, h orcaTerminal, id string, st record.View) (bool, error) {
	unlock, ok := n.directory.Recovery().TryTake(id)
	if !ok {
		return false, orca.TerminalChangedRefusal()
	}
	defer unlock()
	unlockTyping, ok := n.directory.Writes().TryTake(id)
	if !ok {
		return false, orca.TerminalChangedRefusal()
	}
	defer unlockTyping()
	check := func() error {
		current, ok := n.state.Get(id)
		if !ok || current.TaskID() != st.TaskID() || current.WorkspaceHost() != host.Orca || current.WorkspaceID() != st.WorkspaceID() {
			return orca.TerminalChangedRefusal()
		}
		return nil
	}
	return n.closeStoppedOrca(ctx, h, id, st.Pane(), st, check)
}
