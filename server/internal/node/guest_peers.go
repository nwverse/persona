package node

import (
	"context"
	"iter"
	"net"
	"slices"
	"strings"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	toolgate "github.com/nwverse/persona/server/internal/node/secgate/tools"
	"github.com/nwverse/persona/server/internal/nodecmd/localrpc"
	"github.com/nwverse/persona/server/internal/proto"
)

// guestCaller reports whether the socket peer runs inside a guest process tree.
func (n *Node) guestCaller(c net.Conn) bool {
	guests := n.guests(nil)
	if guests.Caller(n.assistantCallers().AssistantCaller(c)) {
		return true
	}
	if c == nil || n.runtimes == nil {
		return false
	}
	pid, err := localrpc.PeerPID(c)
	if err != nil {
		return false
	}
	id, _, ok := n.assistantCallers().RuntimeWorkerSessionInLine(toolgate.Lineage(pid, parentPID), nil, parentPID)
	return guests.Caller(id, ok)
}

// sessionPeer reports whether the peer descends from an assistant process, an assistant-capable runtime host or a tracked
// runtime worker.
func (n *Node) sessionPeer(c net.Conn) bool {
	if c == nil {
		return false
	}
	pid, err := localrpc.PeerPID(c)
	if err != nil {
		return false
	}
	line := toolgate.Lineage(pid, parentPID)
	if _, ok := runtimeextras.FirstMapMatch(line, n.assistantCallers().LocalAssistantRoots()); ok || slices.ContainsFunc(line[1:], func(pid int) bool {
		_, ok := n.liveClaudeForPID(pid)
		return ok || len(n.agentCallers().PanesForKnownPID(pid)) > 0
	}) {
		return true
	}
	if n.runtimes == nil || n.runtimes.AssistantIn(line) != nil {
		return n.runtimes != nil
	}
	_, _, worker := n.assistantCallers().RuntimeWorkerSessionInLine(line, nil, parentPID)
	return worker
}

func (n *Node) guestOrUnloadedAssistantSockCaller(ctx context.Context, c net.Conn) bool {
	kept := func() bool {
		return n.guestCaller(c) || n.assistantCallers().ClosedRuntimeWorkerCaller(c) || n.sessionFlags().VisitorCommand(n.requestOf(c, 1))
	}
	if kept() {
		return true
	}
	if n.state == nil || n.recordsLoaded() || !n.sessionPeer(c) {
		return false
	}
	return n.awaitStateLoaded(ctx) != nil || kept()
}

// localGuestLauncherBootstrap decides whether c is the initial managed-launcher bootstrap of a local guest and returns its
// process.
func (n *Node) localGuestLauncherBootstrap(ctx context.Context, c net.Conn, launcherName string) (*nodeassistant.Process, bool) {
	if c == nil || strings.TrimSpace(launcherName) == "" || n.awaitStateLoaded(ctx) != nil || n.assistantCallers().ClosedRuntimeWorkerCaller(c) {
		return nil, false
	}
	pid, err := localrpc.PeerPID(c)
	if err != nil {
		return nil, false
	}
	id, local, ok := n.assistantCallers().AssistantOriginInLine(toolgate.Lineage(pid, parentPID), parentPID)
	if !ok || !local || id == "" {
		return nil, false
	}
	return nodeassistant.GuestLauncher(id, n.localSessionProc(id), launcherName, n.guests(nil), &n.managed)
}

// requestOf is visitorIn for the peer process or its parents alone.
func (n *Node) requestOf(c net.Conn, from int) (session string, unsure []string) {
	if pid, err := localrpc.PeerPID(c); err == nil {
		return n.visitorIn(toolgate.Lineage(pid, parentPID), from, 0)
	}
	return "", nil
}

// visitorIn attributes a process lineage to a visitor session, or reports the sessions it may belong to. from is where in
// line a session may run; below a visitor's program the attribution is the visitor's or unsure, never the owner's.
func (n *Node) visitorIn(line []int, from, self int) (session string, unsure []string) {
	origins := n.visitorOrigins()
	above := line[min(from, len(line)):]
	if origins.Active(above) {
		if !n.panes.View().LastPanesKnown() {
			_ = n.refreshHosts(context.Background())
		}
		above = origins.Below(above, nodeLineage(), self)
		session, unsure = origins.Attribute(above, n.sessionsInLine(above))
	}
	return origins.Left(session, unsure, line, func(pid int) bool { return len(n.agentCallers().PanesForKnownPID(pid)) > 0 })
}

func (n *Node) visitorOrigins() assistantguest.Origins {
	origins := assistantguest.NewOrigins(n.sessionFlags(), n.sessionOfProcess)
	if n.state == nil {
		return origins
	}
	for id, st := range n.state.Visitors() {
		row, h, found := n.runtimes.rowOf(id)
		listed := found && row.Status != proto.StatusOffline
		var runtime string
		var supported bool
		var pid int
		if listed {
			runtime = h.id()
			supported = n.runtimeSupportsGuest(h)
			pid, _ = n.runtimes.HostStatus(h)
		}
		if origins.Isolated(listed, supported, runtime, func() (alone bool) {
			n.runtimes.VisitorsStart(func(p *nodekit.SessionProcesses, id string) { alone = p.Alone(id) }, id)
			return alone
		}) {
			continue
		}
		origins.Track(id, n.runtimes.RunsIn(id, st.VisitorProcess()), runtime, listed, pid, n.runtimes.pidOf)
		if !origins.Live() {
			_, runs := n.agent(id)
			origins.ObserveLocal(runs || n.localSessionProc(id) != nil, nodekit.Ended(st.StopCause()), func() bool { return n.isAssistantSession(id) })
		}
	}
	return origins
}

// sessionsInLine reads local processes, terminal panes and runtime workers
// only until the visitor owner has enough evidence to identify the peer.
func (n *Node) sessionsInLine(line []int) iter.Seq2[string, bool] {
	return func(yield func(string, bool) bool) {
		roots := n.assistantCallers().LocalAssistantRoots()
		for _, pid := range line {
			if !yield(roots[pid], false) {
				return
			}
			if c, ok := n.liveClaudeForPID(pid); ok && !yield(c.SessionID, false) {
				return
			}
			for _, pane := range n.agentCallers().PanesForKnownPID(pid) {
				if !yield(n.PaneCaller(pane), false) {
					return
				}
			}
		}
		if id, _, ok := n.assistantCallers().RuntimeWorkerSessionInLine(line, nil, parentPID); ok && !yield(id, false) {
			return
		}
		if n.state != nil {
			for id := range n.state.Visitors() {
				if a, runs := n.agent(id); runs && n.agentCallers().PaneMatchesHostProcesses(context.Background(), a.PaneID, line) && !yield(id, true) {
					return
				}
			}
		}
	}
}

func (n *Node) sessionOfProcess(pid int) (string, int) {
	session, runtime := n.runtimes.ownerOfProcess(pid)
	return assistantguest.ProcessSession(n.state, session, n.runtimes.strayOf(session)), runtime
}

// bindRequest binds a socket tool request to the visitor session its peer process belongs to, rewriting the request in
// place. It reports false when the request may still be of an unidentified visitor.
func (n *Node) bindRequest(ctx context.Context, c net.Conn, req *sockRequest) bool {
	if bind, allow := assistantguest.NeedsBinding(ctx, req, n.awaitStateLoaded); !bind {
		return allow
	}
	id, unsure := n.requestOf(c, 0)
	id, ok := assistantguest.Binding(req.SessionID, id, unsure)
	if id != "" {
		assistantguest.Bind(req, id, n.PaneCaller(req.Pane), n.agentCallers().TaskCodexCaller(req.CodexThreadID))
	}
	return ok
}

// runtimeMayAsk reports whether runtime h may ask for tools as session: inside a visitor session, only as that one; and
// not for a session it does not run, or none, while it runs a visitor's (unnamed: that is asked too).
func (n *Node) runtimeMayAsk(ctx context.Context, h *runtimeConn, session string, unnamed bool) bool {
	if n.awaitStateLoaded(ctx) != nil {
		return false
	}
	pid, _ := n.runtimes.HostStatus(h)
	id, unsure := n.visitorIn(toolgate.Lineage(pid, parentPID), 0, pid)
	if !assistantguest.CanAsk(id, unsure, session, func(id string) bool { return n.runtimes.owns(h, id) }) {
		return false
	}
	return n.visitorOrigins().MayAsk(pid, unnamed, func() bool { return n.runtimes.owns(h, session) })
}

func (n *Node) visitorCommandSource(ctx context.Context) (string, func(string) bool, error) {
	loaded := n.awaitStateLoaded(ctx)
	return n.bin, n.sessionFlags().Visitor, loaded
}
