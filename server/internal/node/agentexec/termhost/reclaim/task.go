package reclaim

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr/classic"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

const TaskToken = "persona_task_terminal"

// Work describes the work still attached to a task, as seen by the transcript,
// terminal editor and local process scanner. Only the task path asks for it.
type Work interface {
	SessionOfPID(pane string, pid int) string
	TerminalStatus(id string, a host.Agent) string
	TaskActivity(id, pane string) (bool, error)
	TaskEditor(ctx context.Context, id, pane, agent string) (Editor, error)
	TaskProcesses(ctx context.Context, pid int) (parent map[int]int, members []int, err error)
}

type Editor struct {
	codex       screen.CodexScreen
	held, draft bool
}

func CodexEditor(v screen.CodexScreen) Editor { return Editor{codex: v} }
func PromptEditor(held, draft bool) Editor {
	return Editor{held: held, draft: draft}
}

type task struct {
	flow Flow
	work Work
}

// ForWork binds the process observer used to confirm a task's terminal.
func (f Flow) ForWork(work Work) task { return task{f, work} }

func (n task) TaskReceipt(ctx context.Context, s *proto.Session, pane, token string) *devicewire.TaskTerminal {
	if s.Starting || s.PaneID != pane || s.TabID == "" || s.WorkspaceID == "" ||
		(s.Agent != "claude" && s.Agent != "codex") {
		return nil
	}
	target := devicewire.TaskTerminal{SessionID: s.SessionID, PaneID: s.PaneID, TabID: s.TabID, WorkspaceID: s.WorkspaceID, Token: token}
	if host.ParsePane(target.PaneID).Kind == host.Orca {
		h, ok := n.flow.hosts.Get(host.Orca).(orcaTerminal)
		if !ok {
			return nil
		}
		process := n.orcaTaskAgent(ctx, h, target, false)
		if process.start == "" {
			return nil
		}
		target.PID, target.Process = process.pid, process.start
		return &target
	}
	route, ok := n.taskTerminalRoute(ctx, target)
	if !ok {
		return nil
	}
	target.PID, target.Process = taskTerminalProcess(ctx, route)
	if target.Process == "" {
		return nil
	}
	return &target
}

func (n task) taskTerminalRoute(ctx context.Context, target devicewire.TaskTerminal) (classic.Route, bool) {
	h, ref := n.flow.hosts.Pane(target.PaneID)
	hh, ok := h.(interface {
		Target(context.Context, string) (classic.Route, error)
	})
	if !ok {
		return classic.Route{}, false
	}
	route, err := hh.Target(ctx, ref.ID)
	return route, err == nil
}

func taskTerminalProcess(ctx context.Context, route classic.Route) (int, string) {
	procs, err := route.Client().PaneForeground(ctx, route.PaneID())
	if err != nil || len(procs) != 1 || procs[0].PID <= 0 {
		return 0, ""
	}
	return procs[0].PID, procinfo.StartMark(procs[0].PID)
}

// CloseTaskTerminal closes a single marked pane once the same process, tab and
// workspace are verified. Holding the session's locks excludes Persona sends,
// resumes and launcher switches while the node checks and closes the pane.
func (a Automatic) CloseTaskTerminal(ctx context.Context, work Work, target devicewire.TaskTerminal, authorize func() bool) string {
	n := task{a.flow, work}
	const skipped = devicewire.TaskTerminalSkipped
	if a.grace <= 0 {
		return skipped
	}
	id := target.SessionID
	if !nodeclient.ValidSessionID(id) || !nodeclient.ValidSessionID(target.Token) || target.PID <= 0 || target.Process == "" {
		return skipped
	}
	if host.ParsePane(target.PaneID).Kind == host.Herdr && !a.Allowed(ctx, id) {
		return skipped
	}
	release, ok := n.flow.directory.Recovery().TryTake(id)
	if !ok {
		return skipped
	}
	defer release()
	unlock, ok := n.flow.directory.Writes().TryTake(id)
	if !ok {
		return skipped
	}
	defer unlock()
	if host.ParsePane(target.PaneID).Kind == host.Orca {
		if h, ok := n.flow.hosts.Get(host.Orca).(orcaTerminal); ok {
			return n.closeOrcaTaskTerminal(ctx, h, target, authorize)
		}
		return skipped
	}
	route, ok := n.taskTerminalRoute(ctx, target)
	if !ok {
		return skipped
	}
	agent, ok := taskTerminalAgent(ctx, route, target)
	if !ok || !n.taskTerminalAtRest(ctx, target, agent) {
		return skipped
	}
	pid, process := taskTerminalProcess(ctx, route)
	if pid != target.PID || process != target.Process || !n.taskTerminalProcessesIdle(ctx, pid) {
		return skipped
	}
	tail, err := route.Client().PaneRead(ctx, route.PaneID(), "recent", 24)
	if err != nil || writeTerminalTail(n.flow.dir, id, target.PaneID, tail, localpath.WriteAtomic) != nil {
		return skipped
	}
	attempted, err := route.Client().PaneCloseIf(ctx, route.PaneID(), func() bool {
		if !n.taskTerminalAtRest(ctx, target, agent) || !authorize() {
			return false
		}
		agent, ok := taskTerminalAgent(ctx, route, target)
		return ok && procinfo.StartMark(target.PID) == target.Process && n.taskTerminalLocallyIdle(target, agent)
	})
	if !attempted {
		return skipped
	}
	if err != nil {
		var refused *herdr.Error
		if errors.As(err, &refused) {
			return skipped
		}
		return devicewire.TaskTerminalPending
	}
	n.flow.state.Stopped(id, proto.StopTaskCompleted)
	n.flow.announce.NotifySessions()
	return devicewire.TaskTerminalClosed
}

// taskTerminalAgent reads the selected server directly. Closing the workspace's
// last tab could remove the workspace, so even an exclusive tab needs a neighbor.
func taskTerminalAgent(ctx context.Context, route classic.Route, target devicewire.TaskTerminal) (host.Agent, bool) {
	snap, err := route.Client().Snapshot(ctx)
	if err != nil || snap.InventoryIncomplete || snap.FocusedPaneID == "" || snap.FocusedTabID == "" ||
		snap.FocusedPaneID == route.PaneID() || route.Qualify(snap.FocusedTabID) == target.TabID {
		return host.Agent{}, false
	}
	var panes, otherTabs int
	for _, p := range snap.Panes {
		if p.PaneID == "" || p.TabID == "" || p.WorkspaceID == "" {
			return host.Agent{}, false
		}
		if route.Qualify(p.TabID) == target.TabID && route.Qualify(p.WorkspaceID) != target.WorkspaceID {
			return host.Agent{}, false
		}
		if route.Qualify(p.WorkspaceID) != target.WorkspaceID {
			continue
		}
		if p.TabID != "" && route.Qualify(p.TabID) != target.TabID {
			otherTabs++
			continue
		}
		if p.RestoreError != "" || p.PaneID != route.PaneID() || route.Qualify(p.TabID) != target.TabID ||
			p.Tokens[TaskToken] != target.Token || p.Tokens[TabToken] != target.SessionID {
			return host.Agent{}, false
		}
		panes++
	}
	if panes != 1 || otherTabs == 0 {
		return host.Agent{}, false
	}
	var matched host.Agent
	for _, a := range classic.FromHerdrAgents(route.SessionName(), snap.Agents) {
		if a.PaneID != target.PaneID && a.SessionID() != target.SessionID {
			continue
		}
		if matched.PaneID != "" || a.PaneID != target.PaneID || a.SessionID() != target.SessionID ||
			a.TabID != target.TabID || a.WorkspaceID != target.WorkspaceID ||
			(a.Agent != "claude" && a.Agent != "codex") || a.Attention != "" {
			return host.Agent{}, false
		}
		matched = a
	}
	return matched, matched.AgentStatus == proto.StatusDone || matched.AgentStatus == proto.StatusIdle
}

func (n task) taskTerminalAtRest(ctx context.Context, target devicewire.TaskTerminal, agent host.Agent) bool {
	id, pane := target.SessionID, target.PaneID
	if !n.taskTerminalLocallyIdle(target, agent) {
		return false
	}
	active, err := n.work.TaskActivity(id, pane)
	if err != nil || active {
		return false
	}
	editor, err := n.work.TaskEditor(ctx, id, pane, agent.Agent)
	if err != nil {
		return false
	}
	if agent.Agent == "codex" {
		v := editor.codex
		return v.View == screen.CodexComposer && v.Draft == "" && len(v.Queued) == 0
	}
	return !editor.held && !editor.draft
}

func (n task) taskTerminalLocallyIdle(target devicewire.TaskTerminal, agent host.Agent) bool {
	id, pane := target.SessionID, target.PaneID
	st, mine := n.flow.state.Get(id)
	status := n.work.TerminalStatus(id, agent)
	if !mine || st.Pane() != pane || st.PendingSwitch() != nil || st.StopCause() != proto.StopUnknown ||
		(status != proto.StatusDone && status != proto.StatusIdle) || n.flow.switches.UnderWay(id) || n.flow.sessions.TerminalAssistant(id, false) {
		return false
	}
	if n.flow.starts.Starting(id) {
		return false
	}
	n.flow.mu.Lock()
	defer n.flow.mu.Unlock()
	v := n.flow.panes.View()
	if current, ok := v.AgentOK(id); ok && current.PaneID != pane {
		return false
	}
	for sid, a := range v.Agents() {
		if sid != id && a.PaneID == pane {
			return false
		}
	}
	kept := n.flow.kept.Kept(pane)
	return !n.flow.settings.Driving(id) && v.Session(pane) == id && !kept && v.Wait(pane) == nil &&
		n.flow.terms.Of(id) == nil && n.flow.terms.Of(n.flow.prefix+pane) == nil
}

// taskTerminalProcessesIdle treats unidentified processes sharing the terminal
// or descending from the agent as live work. Its launcher and shell are ancestors.
func (n task) taskTerminalProcessesIdle(ctx context.Context, pid int) bool {
	procs, group, err := n.work.TaskProcesses(ctx, pid)
	if err != nil {
		return false
	}
	if _, ok := procs[pid]; !ok {
		return false
	}
	ancestors := map[int]bool{pid: true}
	for parent := procs[pid]; parent > 0 && !ancestors[parent]; parent = procs[parent] {
		ancestors[parent] = true
	}
	for _, member := range group {
		if !ancestors[member] {
			return false
		}
	}
	return true
}
