package node

import (
	"cmp"
	"context"
	"crypto/hmac"
	"encoding/json"
	"iter"
	"net"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/node/nodekit"
)

// Whose a tool request is: the owner's, or a visitor's (a private chat's, #34993), whose tools the manager narrows. What
// the node can verify says who asks: the process tree, or the runtime connection and its own sessions. What the request
// says of itself (a session, a pane, a Codex thread) may only make it a visitor's. A caller tied so to no session or
// terminal of the owner's is a visitor's while one of theirs that can run commands (sessionState.VisitorOpen), or a start
// of one, is there: on the runtime that asks, or, for a process no runtime runs, on this computer, but for one on a
// runtime that has said which processes run its sessions (runs). With none there, nothing is asked of the owner's.
//
// An Agent with a shell runs as the owner's own user: a process that leaves its tree, or takes a session's secrets from
// another process, cannot be told apart.

// whoAsks is the session a tool request on node.sock is by, and whether a visitor's: session is what the request and its
// pane or thread name, kept unless the caller is found in one of a visitor's. rt is the runtime whose conversation it says
// it is.
func (n *Node) whoAsks(ctx context.Context, c net.Conn, req sockRequest, session string, rt *runtimeConn) (string, bool) {
	pid, err := peerPID(c)
	return n.whoseProcess(ctx, pid, err, parentPID, req, session, rt)
}

// whoseProcess is whoAsks of the process pid (err: why it is not known; parent gives a process's).
func (n *Node) whoseProcess(ctx context.Context, pid int, err error, parent func(int) (int, error), req sockRequest, session string, rt *runtimeConn) (string, bool) {
	if !n.visitorsKnown() {
		return session, false
	}
	var line []int
	if err == nil {
		line = lineage(pid, parent)
	}
	thread := outermostCodexThread(line)
	h, at := n.runtimes.agentsIn(line)
	if h == nil || rt != nil && h != rt {
		h, at = rt, len(line)
	}
	id, theirs := nodekit.WhoseRequest(n.sessionsIn(line, thread, parent), n.sessionsNamed(req, session, thread), n.isVisitorSession,
		func() bool { return n.visitorHere(h) || h == nil && n.codexHoldsVisitors(line) }, func() bool {
			switch {
			case err != nil: // the system does not tell who asks: what it says of itself is all there is
				return n.ownersNamed(req, session)
			case h != nil:
				return n.ownersOn(h, line, at, parent, req)
			}
			return n.ownersIn(ctx, line, parent)
		})
	return cmp.Or(id, session), theirs
}

// runtimeVisitor says the same of session ("" unnamed) of runtime h asking on its own connection, a guest's never. given
// is the id the hub gave the visitor's start that makes it, when it is the only start under way there: what the hub knows
// a conversation by until the start is answered.
func (n *Node) runtimeVisitor(h *runtimeConn, session string, guest bool) (given string, visitor bool) {
	if guest {
		return "", false
	}
	own, _, _ := strings.Cut(session, subagentSep)
	given, may := n.starts.visitors.Asks(h.id(), own)
	theirs, making := n.starts.visitors.Gave(h.id(), own)
	var found []string
	if pid := runtimeConnPID(h); pid > 0 && n.visitorHere(nil) { // one a visitor's session itself started is theirs
		line := lineage(pid, parentPID)
		found = n.sessionsIn(line, outermostCodexThread(line), parentPID)
	}
	isTheirs := func(id string) bool {
		return n.isVisitorSession(id) || id == own && (making && theirs || !making && may)
	}
	if _, visitor = nodekit.WhoseRequest(found, []string{own}, isTheirs, func() bool { return n.visitorHere(h) },
		func() bool { return own != "" && (making || n.runtimes.owns(h, own)) }); making {
		given = ""
	}
	return given, visitor
}

// visitorsKnown says whether the node ever had a visitor's session, or a start may be making one.
func (n *Node) visitorsKnown() bool {
	if n.starts.visitors.Any() || n.state != nil && n.state.anyVisitors() {
		return true
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, all := range []iter.Seq2[string, *assistantProc]{n.processes.Active(), n.processes.Keys()} {
		for _, p := range all {
			if p.visitor {
				return true
			}
		}
	}
	return false
}

func (s *stateFile) anyVisitors() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, st := range s.Sessions {
		if st.Visitor {
			return true
		}
	}
	return false
}

// visitorStartOpen says whether a visitor's start of launcher (kind: as asked) runs something that can run commands: all
// but Claude Code in a terminal, which is given no tool of its own. A runtime's own start says so itself.
func (n *Node) visitorStartOpen(launcher, kind string) bool {
	return n.startAgentType(launcher, kind) != "claude" || isDesktopLauncher(launcher)
}

// visitorHere says whether a visitor's session that can run commands, or a start of one, is on runtime h, or (nil) on
// this computer.
func (n *Node) visitorHere(h *runtimeConn) bool {
	scope := ""
	if h != nil {
		scope = h.id()
	}
	if _, may := n.starts.visitors.Asks(scope, ""); may {
		return true
	} else if n.state == nil {
		return false
	}
	return slices.ContainsFunc(n.state.openVisitors(), func(id string) bool {
		at, _, traced, may := n.visitorAt(id)
		return may && (h == nil && !traced || h != nil && at == h)
	})
}

// visitorAt says where visitor's session id is: on a runtime or not, h when that is connected; traced, when the node can
// tell now which of its processes run it; and whether it may still ask (nodekit.VisitorMayAsk): until something shows it
// over, which the node having started since, a runtime being away or a list not read yet does not.
func (n *Node) visitorAt(id string) (h *runtimeConn, on, traced, may bool) {
	st, _ := n.state.get(id)
	last := st.StartedAt
	for _, at := range []time.Time{st.VisitorAt, time.Unix(st.RanAt, 0)} {
		if at.After(last) {
			last = at
		}
	}
	rollout := n.codexPath(id)
	if info, err := os.Stat(cmp.Or(rollout, n.transcriptPath(id))); err == nil && info.ModTime().After(last) {
		last = info.ModTime()
	}
	h, on, live, over, unlisted := n.runtimes.visitorOn(id, cmp.Or(st.VisitorOn, st.EngineRuntime))
	n.mu.Lock()
	p := n.processes.Session(id)
	_, listed := n.agents[id]
	if l, ok := n.layouts[host.ParsePane(st.Pane).Kind]; st.Pane != "" && ok && !slices.ContainsFunc(l.panes, func(p host.Agent) bool { return p.PaneID == st.Pane }) {
		over = l.at // its terminal is gone
	}
	n.mu.Unlock()
	gone := func() bool {
		if on {
			return unlisted
		} else if rollout != "" || st.Launcher == codexAppLauncher || n.startAgentType(st.Launcher, "") == "codex" {
			held, whole := n.openCodexThreads(nil)
			return whole && !slices.Contains(held, id)
		}
		c, _ := n.liveClaudeByIDIn(id, nil)
		return n.starts.exits.Exited(id, c.pid)
	}
	may = nodekit.VisitorMayAsk(live || listed || p != nil && p.alive() || n.codexWaitByID(id) != nil, last, time.Now(), gone, st.VisitorLeft, n.starts.computerBootAt, over)
	return h, on, h != nil && h.runs(id), may
}

// visitorOn is the runtime visitor's session id is on (on: there is one, said or known; h: it is connected), and what
// that shows: live, listed as such; over, when it said it is not, or when the processes that ran it there were found to
// have ended with its connection; unlisted, when the runtime has listed its sessions and not this one.
func (b *runtimeRegistry) visitorOn(id, said string) (h *runtimeConn, on, live bool, over time.Time, unlisted bool) {
	if b == nil {
		return nil, said != "", false, time.Time{}, false
	}
	h, _, _ = b.belongs(id)
	b.mu.Lock()
	defer b.mu.Unlock()
	runtime := cmp.Or(b.known[id].runtime, said)
	if h == nil && runtime != "" {
		h = b.byRuntime(runtime)
	}
	if h == nil {
		if last := b.last[runtime]; last != nil && last.ended(id) {
			over = time.Now()
		}
		return nil, runtime != "", false, over, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	row, has := h.rowLocked(id)
	if live = has && !h.closed[id] && isLiveRuntimeSessionRow(row); has && !live {
		over = time.Now()
	}
	return h, true, live, over, h.sessionsListed && !has
}

// markLostVisitorStarts marks those of runtime h's sessions that a visitor's start whose answer was lost made as the
// visitors': the book stops holding such a start after a time, and they go on. Not before the node has read its records,
// which say what of them is the owner's.
func (n *Node) markLostVisitorStarts(h *runtimeConn) {
	if !n.recordsLoaded() {
		return
	}
	h.mu.Lock()
	list := slices.Clone(h.sessions)
	h.mu.Unlock()
	for i := range list {
		if s := &list[i]; n.starts.visitors.Made(h.id(), s.SessionID, realPath(s.Cwd)) {
			if st, had := n.state.get(s.SessionID); !had || st.Visitor {
				_ = n.markVisitorStart(nil, s)
			}
		}
	}
}

func (n *Node) markAllLostVisitorStarts() {
	for _, h := range n.runtimes.ready() {
		n.markLostVisitorStarts(h)
	}
}

// processes are those h said run its session id: the one it pinned it to, or all that run its sessions.
func (h *runtimeConn) processes(id string) (pinned, agents []int) {
	for pid, session := range h.sessionPIDs {
		if session == id {
			pinned = append(pinned, pid)
		}
	}
	return pinned, h.agentPIDs
}

// runs says whether the node can tell now which processes run h's session id: those h said do are still the same ones.
// What is in none of these is not of that session.
func (h *runtimeConn) runs(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	pinned, agents := h.processes(id)
	return h.pid > 0 && (runtimereg.Current(pinned, h.sessionProcIDs, hostPIDStillIs) || runtimereg.Current(agents, h.agentProcIDs, hostPIDStillIs))
}

// ended says whether every process h said runs session id has ended; false when it said none.
func (h *runtimeConn) ended(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	pinned, agents := h.processes(id)
	return len(pinned)+len(agents) > 0 && (len(pinned) == 0 || runtimereg.Gone(pinned, h.sessionProcIDs)) && (len(agents) == 0 || runtimereg.Gone(agents, h.agentProcIDs))
}

// noteVisitor keeps what a call says of a visitor's session that can run commands: that a message goes to it, or, once the
// call is done, that it was archived or closed. An archive the tool refused is one in Persona still.
func (n *Node) noteVisitor(method string, params json.RawMessage, done bool) {
	sent := strings.HasPrefix(method, "session.send") || method == "assistant.send"
	archived := strings.HasPrefix(method, "session.archive")
	if (done || !sent && !archived && method != "session.unarchive") && (!done || method != "session.close") {
		return
	}
	var p struct {
		SessionID string `json:"session_id"`
	}
	if json.Unmarshal(params, &p) != nil || p.SessionID == "" || n.state == nil {
		return
	}
	n.state.update(p.SessionID, func(st *sessionState) bool {
		switch now := time.Now().UTC(); {
		case !st.VisitorOpen:
			return false
		case sent:
			st.VisitorAt = now
		case method == "session.unarchive":
			st.VisitorLeft = time.Time{}
		default:
			st.VisitorLeft = now
		}
		return true
	})
}

// openVisitors are the visitors' sessions that can run commands.
func (s *stateFile) openVisitors() (ids []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, st := range s.Sessions {
		if st.VisitorOpen {
			ids = append(ids, id)
		}
	}
	return ids
}

// sessionsIn are the sessions the processes of line are in, the caller first: by the process itself, or by the environment
// it was started with, whose Codex thread (thread: the outermost) hides a pane that names another's.
func (n *Node) sessionsIn(line []int, thread string, parent func(int) (int, error)) (ids []string) {
	roots, node := n.localAssistantRoots(), nodeLineage()
	for _, pid := range line {
		if slices.Contains(node, pid) {
			break
		}
		ids = append(ids, roots[pid])
		if c, ok := n.liveClaudeForPID(pid); ok {
			ids = append(ids, c.SessionID, n.t3codeThreadOf(c, parent))
		}
		panes := n.panesForKnownPID(pid)
		if thread == "" {
			panes = append(panes, n.panesOfPID(pid)...)
		}
		for _, pane := range panes {
			ids = append(ids, n.paneCaller(pane))
		}
	}
	if h, i := n.runtimes.agentsIn(line); h != nil {
		worker, _ := n.runtimeWorkerInLine(h, line, parent)
		ids = append(ids, n.runtimes.sessionForPID(h, line[i]), worker)
	}
	return append(ids, n.taskCodexCaller(thread))
}

// sessionsNamed are those the request names. The pane its environment holds may be another's when it is of a Codex the
// owner's thread is known to run in (a shared daemon keeps the environment it was started with).
func (n *Node) sessionsNamed(req sockRequest, session, thread string) []string {
	ids := []string{session, req.SessionID, n.taskCodexCaller(req.CodexThreadID)}
	if n.taskCodexCaller(thread) == "" || n.starts.visitors.Of(req.Pane) != "" {
		ids = append(ids, n.paneCaller(req.Pane))
	}
	return ids
}

// agentsIn is the runtime a process of line is of, and that process's index in it: the runtime's own, a session's, or
// one outside both that it says runs its sessions (runtime.agent_pids), the nearest.
func (b *runtimeRegistry) agentsIn(line []int) (*runtimeConn, int) {
	h, at := b.localIn(line)
	if b == nil {
		return h, at
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, c := range b.conns {
		c.mu.Lock()
		for _, pid := range c.agentPIDs {
			if i := slices.Index(line, pid); c.ready && c.daemon == "" && !c.superseded && i > 0 && (h == nil || i < at) && hostPIDMatches(pid, c.agentProcIDs) {
				h, at = c, i
			}
		}
		c.mu.Unlock()
	}
	return h, at
}

// ownersOn says whether line, in the tree of runtime h (its process, or one of its session's, at at), is in a session the
// node knows as the owner's: by the process h runs it in, or the ticket h was given for it.
func (n *Node) ownersOn(h *runtimeConn, line []int, at int, parent func(int) (int, error), req sockRequest) bool {
	roots := n.localAssistantRoots()
	if slices.ContainsFunc(line[:at], func(pid int) bool { return roots[pid] != "" }) {
		return true
	}
	id := n.sessionTicket(req, h)
	if at < len(line) {
		id = cmp.Or(n.runtimes.sessionForPID(h, line[at]), id)
	}
	if worker, ok := n.runtimeWorkerInLine(h, line, parent); ok {
		id = worker
	}
	_, may := n.starts.visitors.Asks(h.id(), id)
	return id != "" && n.runtimes.owns(h, id) && !may
}

// ownersIn says whether line, of no runtime, is in a session the node knows as the owner's: a conversation of the
// node's, a terminal's Agent, a Claude Code, or a Codex that holds threads of theirs alone. A Claude Code a program runs
// (the Agent SDK) is that program's, which the node does not know but for T3 Code's. What a process was started with is no proof: a visitor's
// command sets that as it likes.
func (n *Node) ownersIn(ctx context.Context, line []int, parent func(int) (int, error)) bool {
	roots, node := n.localAssistantRoots(), nodeLineage()
	if i := slices.IndexFunc(line, func(pid int) bool { return slices.Contains(node, pid) }); i >= 0 {
		line = line[:i]
	}
	owners, visitors := n.codexIn(line)
	if visitors {
		return false
	}
	// A terminal's Agent is no start's of a visitor's in another: one in its own is told by it (paneCaller).
	owner := func(pane string) bool { id := n.paneCaller(pane); return id != "" && !n.isVisitorSession(id) }
	for _, pid := range line {
		if roots[pid] != "" {
			return true
		} else if c, ok := n.liveClaudeForPID(pid); ok {
			if strings.HasPrefix(c.Entrypoint, "sdk") {
				return n.knownOwners(n.t3codeThreadOf(c, parent)) // T3 Code says which of its threads this is
			}
			return !desktopEntrypoint(c.Entrypoint) || n.knownOwners(c.SessionID)
		} else if slices.ContainsFunc(n.panesForKnownPID(pid), owner) {
			return true
		}
		for _, pane := range n.panesOfPID(pid) {
			if owner(pane) && n.paneMatchesHostProcesses(ctx, pane, line) {
				return true
			}
		}
	}
	return owners && !slices.ContainsFunc(n.state.openVisitors(), func(id string) bool { // theirs may run a Codex too
		_, on, traced, may := n.visitorAt(id)
		return on && !traced && may
	})
}

// codexIn says whether the Codex processes of line hold threads open, all of them read and the owner's, or any that is, or
// may be, a visitor's: an app's one process runs them all.
func (n *Node) codexIn(line []int) (owners, visitors bool) {
	held, whole := n.openCodexThreads(line)
	visitors = slices.ContainsFunc(held, func(id string) bool { return !n.knownOwners(id) })
	return len(held) > 0 && whole && !visitors, visitors
}

// codexHoldsVisitors says whether a Codex process of line holds a visitor's thread open, one shown over elsewhere (its
// terminal gone, archived) included: an app may have opened it.
func (n *Node) codexHoldsVisitors(line []int) bool {
	if n.state == nil || len(n.state.openVisitors()) == 0 {
		return false
	}
	held, _ := n.openCodexThreads(line)
	return slices.ContainsFunc(held, n.isVisitorSession)
}

// openCodexThreads are the sessions ("" one not known) of the threads Codex processes, those of line alone if given, hold open,
// and whether all of them could be read.
func (n *Node) openCodexThreads(line []int) (held []string, whole bool) {
	if n.codices == nil {
		return nil, false
	}
	n.codices.mu.Lock()
	scan, checked := n.codices.scan, n.codices.checked
	n.codices.mu.Unlock()
	var procs []codexProcess
	switch whole = true; {
	case checked != nil:
		procs, whole = checked()
	case scan != nil:
		procs = scan()
	default:
		procs, whole = scanCodexProcessesChecked()
	}
	if line != nil {
		procs = slices.DeleteFunc(procs, func(p codexProcess) bool { return !slices.Contains(line, p.pid) })
	}
	open, read := scanOpenRollouts(procs)
	for _, p := range procs {
		home := canonicalCodexHome(cmp.Or(p.home, n.codexHome()), n.home)
		for _, path := range open[p.pid] {
			if thread := cmp.Or(rolloutThreadID(home, path), rolloutID(path)); pathWithin(path, home) && thread != "" && !metaOf(home, path).sub {
				held = append(held, n.taskCodexCaller(thread))
			}
		}
	}
	return held, whole && read
}

// ownersNamed says whether the request names a session, thread or pane, and each it names is one the node knows as the
// owner's.
func (n *Node) ownersNamed(req sockRequest, session string) bool {
	named := false
	for _, says := range [][2]string{{req.SessionID, cmp.Or(session, req.SessionID)}, {req.CodexThreadID, n.taskCodexCaller(req.CodexThreadID)}, {req.Pane, n.paneCaller(req.Pane)}} {
		if says[0] == "" {
			continue
		} else if named = true; !n.knownOwners(says[1]) {
			return false
		}
	}
	return named
}

// knownOwners says whether the node knows id as a session, no visitor's, from before every visitor's start under way.
func (n *Node) knownOwners(id string) bool {
	id, _, _ = strings.Cut(id, subagentSep)
	_, may := n.starts.visitors.Asks("", id)
	return id != "" && !may && !n.isVisitorSession(id) && n.sessionsBefore(true)[id]
}

// sessionTicket is the session of runtime h the request proves it is by with the ticket h was given for it ("" none).
func (n *Node) sessionTicket(req sockRequest, h *runtimeConn) string {
	runtime, token, _ := strings.Cut(req.SessionTicket, ":")
	if want, err := a2aMCPDigest(runtime, req.SessionID); err != nil || req.SessionID == "" || runtime != h.id() || !hmac.Equal([]byte(want), []byte(token)) {
		return ""
	}
	return req.SessionID
}
