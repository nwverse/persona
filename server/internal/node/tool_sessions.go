package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	toolgate "github.com/nwverse/persona/server/internal/node/secgate/tools"
)

// The registry provides observations. It does not choose a caller or resolve
// competing claims to a session.
func (b *runtimeRegistry) LocalProcess(line, desktopPIDs []int) (*runtimeConn, int, string, toolgate.RuntimeKind) {
	var h *runtimeConn
	var at int
	if len(desktopPIDs) == 0 {
		h, at = b.localIn(line)
	} else {
		h, at = b.localAgyDesktopIn(line, desktopPIDs)
	}
	if h == nil || at <= 0 {
		return nil, at, "", toolgate.RuntimeKind{}
	}
	pinned := b.sessionForPID(h, line[at])
	h.mu.Lock()
	kind := toolgate.NewRuntimeKind(h.hello.Runtime, h.hello.Agent, h.daemon != "")
	h.mu.Unlock()
	return h, at, pinned, kind
}

func (b *runtimeRegistry) LiveOwner(h *runtimeConn, id string) bool { return b.ownsLive(h, id) }
func (b *runtimeRegistry) SessionWithSuffix(h *runtimeConn, suffix string, live bool) string {
	if live {
		return b.uniqueLiveSessionWithSuffix(h, suffix)
	}
	return b.uniqueSessionWithSuffix(h, suffix)
}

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
func (s streamSite) LiveTerminals() []string        { return s.n.livePanes() }
func (s streamSite) ShellLineage(lookup context.Context, pane string, line, ancestors []int) bool {
	h, ref, err := s.n.paneHost(pane)
	classic, ok := h.(*herdrHost)
	if err != nil || !ok {
		return false
	}
	return classic.MatchesShellLineage(lookup, ref.ID, line, ancestors, agentPrograms.OnDisk("codex"), processExecPath)
}

func (n *Node) agentCallers() toolgate.Agents[runtimeConn] {
	sources := portSources{n: n}
	terminals := toolgate.NewTerminals(&n.panes, sources, streamSite{n: n}, n.hosts != nil, n.claudeDirsOwner(), nodeLineage)
	return toolgate.NewAgents(n.assistantCallers(), terminals, codexThreads{n.codexPool}, sources, n.runtimes, assistantRuntimeDriver{n}, paneEnvOfPID)
}
