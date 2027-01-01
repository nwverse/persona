package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	termherdr "github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	toolgate "github.com/nwverse/persona/server/internal/node/secgate/tools"
)

type codexThreads struct{ pool *codexdaemon.Registry }

func (r codexThreads) ThreadSessions(thread string) []string {
	if r.pool == nil {
		return nil
	}
	var ids []string
	for id, src := range r.pool.Sources() {
		if src.Thread() == thread {
			ids = append(ids, id)
		}
	}
	return ids
}

func (r codexThreads) SessionThread(id string) string {
	if r.pool == nil {
		return ""
	}
	src, ok := r.pool.Source(id)
	if !ok {
		return ""
	}
	return src.Thread()
}

func (r codexThreads) ThreadHomes() (string, []string) {
	if r.pool == nil {
		return "", nil
	}
	return r.pool.ObservedHomes()
}

// Copy pane observations under their owners' locks. PID reuse checks read the
// OS after releasing both locks.
func (s portSources) PaneObservations(pid int) toolgate.PaneObservations {
	n := s.n
	var found toolgate.PaneObservations
	n.mu.Lock()
	for _, a := range n.panes.View().Agents() {
		if a.PaneID != "" && a.ForegroundPID == pid {
			found.Foreground(a.PaneID)
		}
	}
	for pane, cached := range n.codexPanePIDs {
		if cached.pid == pid {
			found.Codex(pane, cached.start)
		}
	}
	for pane, c := range n.panePIDs {
		if c.pid == pid {
			found.Claude(pane)
		}
	}
	n.mu.Unlock()
	if r := n.codexPool; r != nil {
		for pane, start := range r.ProcessPanes(pid) {
			found.Codex(pane, start)
		}
	}
	return found
}

func (s portSources) ClaudeThread(pid int, parent func(int) (int, error)) (string, string, bool) {
	c, ok := s.n.liveClaudeForPID(pid)
	if !ok {
		return "", "", false
	}
	return c.SessionID, s.n.t3codeThreadOf(c, parent), true
}

func (s portSources) CodexThread(thread string, line []int, parent func(int) (int, error)) (string, bool) {
	return s.n.t3codeCodexThreadOf(thread, line, parent)
}

func (s portSources) DesktopPIDs() []int            { return s.n.agyDesktopHostPIDs() }
func (s streamSite) PaneSession(pane string) string { return s.n.PaneCaller(pane) }
func (s streamSite) LiveTerminals() []string        { return termherdr.LivePanes(s.n.panes.View()) }
func (s streamSite) ShellLineage(lookup context.Context, pane string, line, ancestors []int) bool {
	h, ref, err := s.n.paneHost(pane)
	classic, ok := h.(*herdrHost)
	if err != nil || !ok {
		return false
	}
	return classic.MatchesShellLineage(lookup, ref.ID, line, ancestors, agentPrograms.OnDisk("codex"), processExecPath)
}

func (n *Node) agentCallers() toolgate.Agents[runtimeowner.Conn] {
	sources := portSources{n: n}
	terminals := toolgate.NewTerminals(&n.panes, sources, streamSite{n: n}, n.hosts != nil, n.claudeDirsOwner(), nodeLineage)
	return toolgate.NewAgents(n.assistantCallers(), terminals, codexThreads{n.codexPool}, sources, n.runtimes, assistantRuntimeDriver{n}, paneEnvOfPID)
}
