package tools

import (
	"errors"
	"log"
	"net"
	"slices"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodecmd/localrpc"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/procinfo"
)

// Only verified assistant processes and their descendants may use connectors via personad tool.
//
// The MCP server's requests (mcp.tools, mcp.call) have their own process checks (MCPAssistantOf): its PERSONA_ASSISTANT is
// repeated by every process started with the assistant's environment, an agent in an engine started from the
// assistant's Bash tool among them. Such an agent still counts as the assistant while its engine stays a descendant of
// the assistant's process (a server the Bash tool did not detach), as any program run there does.

// ancestorsMost bounds the walk up the process tree.
const ancestorsMost = 64

// Worker is one observation from the registry. The host pointer is an opaque
// identity, never a way to call back into the runtime.
type Worker[H any] struct {
	host            *H
	runtimePID, pid int
	procID          osproc.ProcIdentity
	session         string
}

func NewWorker[H any](host *H, runtimePID, pid int, procID osproc.ProcIdentity, session string) Worker[H] {
	return Worker[H]{host, runtimePID, pid, procID, session}
}

type WorkerRegistry[H any] interface {
	WorkerSnapshot(closed, active bool, parent func(int) (int, error)) []Worker[H]
	SessionOwner(id string) (*H, bool)
	AssistantIn([]int) *H
	HostStatus(*H) (int, bool)
}

type GuestSessions interface {
	Resolve(id, cwd string) (bool, bool, string, []string, string)
}

type AssistantSessions[H any] interface {
	RuntimeSupportsGuest(*H) bool
	RuntimeSessionID(string) bool
	CanonicalSession(string) string
	ReconnectingAgy([]int) bool
	Carries(string) bool
}

// Assistants resolves local and runtime processes using the same nearest-worker
// rule on CLI and MCP calls. It owns no runtime connection or process lock.
type Assistants[H any] struct {
	processes     *nodeassistant.Owner
	cursor        *cursor.AssistantRootStore
	cursorEnabled bool
	runtimes      WorkerRegistry[H]
	sessions      AssistantSessions[H]
	guests        GuestSessions
	logger        *log.Logger
	startMark     func(int) string
}

func NewAssistants[H any](processes *nodeassistant.Owner, roots *cursor.AssistantRootStore, enabled bool, registry WorkerRegistry[H], sessions AssistantSessions[H], guests GuestSessions, logger *log.Logger, startMark func(int) string) Assistants[H] {
	return Assistants[H]{processes, roots, enabled, registry, sessions, guests, logger, startMark}
}

func (n Assistants[H]) supportsAssistant(h *H) bool { _, ok := n.runtimes.HostStatus(h); return ok }
func (n Assistants[H]) runtimePID(h *H) int         { pid, _ := n.runtimes.HostStatus(h); return pid }
func (n Assistants[H]) owns(h *H, id string) bool {
	owner, _ := n.runtimes.SessionOwner(id)
	return owner != nil && owner == h
}

// AssistantCaller is the assistant conversation whose process is c's peer or an ancestor of it.
func (n Assistants[H]) AssistantCaller(c net.Conn) (string, bool) {
	pid, err := localrpc.PeerPID(c)
	if err != nil {
		return "", false
	}
	return n.AssistantOf(pid, procinfo.Parent)
}

// AssistantOf is the assistant conversation whose process is pid or an ancestor of it (parent gives a process's).
// It walks pid's lineage nearest-first and stops at any tracked runtime worker (closed, revoked, or unbound) so a
// descendant of a closed/unbound guest or inbox worker can never escalate to an outer assistant process.
func (n Assistants[H]) AssistantOf(pid int, parent func(int) (int, error)) (string, bool) {
	id, _, ok := n.AssistantOriginInLine(Lineage(pid, parent), parent)
	return id, ok
}

// AssistantOriginInLine distinguishes a local assistant from an attested runtime worker.
func (n Assistants[H]) AssistantOriginInLine(line []int, parent func(int) (int, error)) (id string, local bool, ok bool) {
	id, rt, _ := n.assistantProcessInLine(line, parent)
	return id, id != "" && rt == nil, id != ""
}

// Both CLI and MCP callers stop at the nearest tracked worker, even when it was revoked.
func (n Assistants[H]) assistantProcessInLine(line []int, parent func(int) (int, error)) (id string, rt *H, blocked bool) {
	localRoots := n.LocalAssistantRoots()
	activeBound := map[int]Worker[H]{}
	allTracked := map[int]bool{}
	for _, w := range n.runtimes.WorkerSnapshot(false, true, nil) {
		if w.Valid(parent) && n.RuntimeWorkerBoundToSession(w.host, w.session) {
			activeBound[w.pid] = w
		}
	}
	for _, w := range n.runtimes.WorkerSnapshot(true, true, parent) {
		if w.session != "" && w.Valid(parent) {
			allTracked[w.pid] = true
		}
	}
	for _, p := range line {
		if id, ok := localRoots[p]; ok {
			return id, nil, false
		}
		if bw, ok := activeBound[p]; ok {
			return bw.session, bw.host, false
		}
		if allTracked[p] {
			return "", nil, true
		}
	}
	return "", nil, false
}

func StrictDescendant(pid, ancestor int, parent func(int) (int, error)) bool {
	return runtimeextras.StrictDescendant(pid, ancestor, ancestorsMost, parent)
}

// Lineage is pid and its ancestors, nearest first, as far as parent tells: up to ancestorsMost, init not included.
func Lineage(pid int, parent func(int) (int, error)) []int {
	return runtimeextras.Lineage(pid, ancestorsMost, parent)
}

func (n Assistants[H]) RuntimeWorkerBoundToSession(h *H, session string) bool {
	if h == nil || !n.supportsAssistant(h) || session == "" {
		return false
	}
	if isGuest, _, kind, tools, _ := n.guests.Resolve(session, ""); isGuest {
		if !n.sessions.RuntimeSessionID(session) {
			return false
		}
		owner, known := n.runtimes.SessionOwner(session)
		if known && owner != h {
			return false
		}
		if sessionassistant.CheckGuestToolsForKind(kind, tools) == nil {
			return owner == h && n.sessions.RuntimeSupportsGuest(h)
		}
		return true
	}
	return n.RuntimeAssistantChat(h, session)
}

func (n Assistants[H]) AssistantRoots() map[int]string {
	roots := n.LocalAssistantRoots()
	for _, worker := range n.runtimes.WorkerSnapshot(false, true, nil) {
		if _, exists := roots[worker.pid]; !exists && worker.Valid(procinfo.Parent) &&
			n.RuntimeWorkerBoundToSession(worker.host, worker.session) {
			roots[worker.pid] = worker.session
		}
	}
	return roots
}

// LocalAssistantRoots are the processes this node runs for the assistant, by pid, each with the session its calls go to
// the hub with: a conversation's, the warm spare's (its MCP server lists the tools as it starts, before a conversation
// adopts it), and a Codex process's key until its thread exists (the key its MCP server says, resolveAssistantKey).
func (n Assistants[H]) LocalAssistantRoots() map[int]string {
	type root struct {
		id, start string
	}
	found := map[int]root{}
	// The query already excludes exited/reaped processes and copies the launch
	// identity; visitor ids keep precedence over the session or Codex key.
	for _, r := range n.processes.PIDRoots() {
		id := r.Session
		if id == "" {
			id = string(r.ID)
		}
		if r.Visitor != "" {
			id = r.Visitor
		} else if id == "" {
			id = r.CXKey
		}
		if id != "" {
			found[r.PID] = root{id, r.Start}
		}
	}
	n.cursor.CollectLocalRoots(n.cursorEnabled, func(pid int, sid, start string) {
		if _, exists := found[pid]; !exists {
			found[pid] = root{sid, start}
		}
	})
	roots := make(map[int]string, len(found))
	for pid, r := range found {
		// Read outside the process registry (it reads the system's process table). A pid whose start mark has changed since the
		// process started is another process now; without a mark at start ("" where the system does not tell) the
		// liveness above is all there is.
		if r.start != "" && n.startMark(pid) != r.start {
			continue
		}
		roots[pid] = r.id
	}
	return roots
}

// MCPSession is the session and the assistant's word an MCP server's request (mcp.tools, mcp.call) goes to the hub
// with. The server's word that it is the assistant's is taken only when the node says so too (MCPAssistantOf, for the
// process at the other end of c); a request it refuses goes as an agent's, with the session it names. A request that
// does not say so is not made one. rt is the connected runtime whose assistant conversation it is (Antigravity's, whose
// MCP server is `personad mcp` too), nil for one this node runs itself.
func (n Assistants[H]) MCPSession(c net.Conn, req nodeclient.Request) (string, bool, *H) {
	if !req.Assistant {
		if bound, ok := n.AssistantCaller(c); ok {
			// A process spawned for an assistant conversation (including an attested origin:inbox worker)
			// must never strip its session identity or origin by setting assistant=false. Keep assistant=false
			// (no privilege escalation) while locking session_id to the OS-verified conversation.
			return n.sessions.CanonicalSession(bound), false, nil
		}
		return req.SessionID, false, nil
	}
	pid, err := localrpc.PeerPID(c)
	if id, rt, ok := n.MCPAssistantOf(pid, err, procinfo.Parent, req.SessionID); ok {
		return id, true, rt
	}
	if n.logger != nil {
		n.logger.Printf("%s: the caller (pid %d) says it is the assistant, but its process is not one Persona runs for the assistant: answered as an agent's", req.Kind, pid)
	}
	return req.SessionID, false, nil
}

// MCPAssistantOf is the session of the assistant conversation whose MCP server is the process pid (err: why it is not
// known; parent gives a process's; session: the one the request names), or false:
//   - pid or an ancestor is a process this node runs for the assistant: that conversation's session, whatever the
//     request names;
//   - pid or an ancestor is a connected runtime that runs assistant conversations (caps.assistant): they run in the
//     runtime's processes, not the node's (assistant_runtime.go), and the runtime names their sessions, so the
//     request's, when it can be one of that runtime's assistant conversations (RuntimeMayName);
//   - the system does not tell who is at the other end of a socket (localrpc.ErrNoPeer): the request's session, if it is one
//     this node runs for the assistant, or an assistant conversation of a connected runtime that runs them.
//
// Any other caller is not the assistant. The runtime is the one that vouches (nil: a process of this node's).
func (n Assistants[H]) MCPAssistantOf(pid int, err error, parent func(int) (int, error), session string) (string, *H, bool) {
	if errors.Is(err, localrpc.ErrNoPeer) {
		canonical := n.sessions.CanonicalSession(session)
		if n.assistantSession(canonical) {
			return canonical, nil, true
		}
		if h, _ := n.runtimes.SessionOwner(session); n.RuntimeAssistantChat(h, session) {
			return session, h, true
		}
		return "", nil, false
	}
	if err != nil {
		return "", nil, false
	}
	line := Lineage(pid, parent)
	if id, rt, blocked := n.assistantProcessInLine(line, parent); blocked || id != "" {
		return id, rt, !blocked
	}
	if h := n.runtimes.AssistantIn(line); h != nil {
		if n.RuntimeMayName(h, session) {
			return session, h, true
		}
	} else if _, agy := panebind.ConversationID(session, "agy"); agy && n.sessions.ReconnectingAgy(line) &&
		n.sessions.Carries(session) && n.RuntimeMayName(nil, session) {
		return session, nil, true
	}
	return "", nil, false
}

// RuntimeWorkerInLine returns the session of the nearest active verified assistant or guest worker of h present in
// process lineage line, ignoring any self-reported session ID.
func (n Assistants[H]) RuntimeWorkerInLine(h *H, line []int, parent func(int) (int, error)) (string, bool) {
	if h == nil || len(line) == 0 {
		return "", false
	}
	hPID := n.runtimePID(h)
	activeBound := map[int]string{}
	for _, w := range n.runtimes.WorkerSnapshot(false, true, nil) {
		if w.host != h {
			continue
		}
		if w.Valid(parent) && n.RuntimeWorkerBoundToSession(h, w.session) {
			activeBound[w.pid] = w.session
		}
	}
	if len(activeBound) == 0 {
		return "", false
	}
	allTracked := map[int]struct{}{}
	for _, w := range n.runtimes.WorkerSnapshot(true, true, nil) {
		if w.host != h && (hPID <= 0 || w.runtimePID != hPID) {
			continue
		}
		if w.Valid(parent) && w.session != "" {
			allTracked[w.pid] = struct{}{}
		}
	}
	for _, pid := range line {
		if id, ok := activeBound[pid]; ok {
			return id, true
		}
		if _, tracked := allTracked[pid]; tracked {
			return "", false
		}
	}
	return "", false
}

func (w Worker[H]) Valid(parent func(int) (int, error)) bool {
	if w.procID.Start != "" {
		return w.procID.StillIs(w.pid)
	}
	return StrictDescendant(w.pid, w.runtimePID, parent)
}

// ClosedRuntimeWorkerInLine reports whether the nearest runtime worker ancestor in line is a closed/revoked worker
// (with no closer active worker in line).
func (n Assistants[H]) ClosedRuntimeWorkerInLine(line []int, h *H, parent func(int) (int, error)) (string, bool) {
	if len(line) == 0 {
		return "", false
	}
	hPID := n.runtimePID(h)
	activeRoots := map[int]struct{}{}
	for _, w := range n.runtimes.WorkerSnapshot(false, true, nil) {
		if h != nil && w.host != h {
			continue
		}
		if w.Valid(parent) {
			activeRoots[w.pid] = struct{}{}
		}
	}
	closedRoots := map[int]string{}
	for _, w := range n.runtimes.WorkerSnapshot(true, false, nil) {
		if h != nil && w.host != h && (hPID <= 0 || w.runtimePID != hPID) {
			continue
		}
		if w.Valid(parent) && w.session != "" {
			closedRoots[w.pid] = w.session
		}
	}
	if len(closedRoots) == 0 {
		return "", false
	}
	for _, pid := range line {
		if _, active := activeRoots[pid]; active {
			return "", false
		}
		if id, closed := closedRoots[pid]; closed {
			return id, true
		}
	}
	return "", false
}

// ClosedRuntimeWorkerCaller reports whether the process at the other end of c descends from a closed or revoked
// runtime worker (with no closer active worker ancestor).
func (n Assistants[H]) ClosedRuntimeWorkerCaller(c net.Conn) bool {
	if c == nil {
		return false
	}
	pid, err := localrpc.PeerPID(c)
	if err != nil {
		return false
	}
	_, closed := n.ClosedRuntimeWorkerInLine(Lineage(pid, procinfo.Parent), nil, procinfo.Parent)
	return closed
}

// RuntimeWorkerSessionInLine finds the nearest runtime assistant worker PID in line without requiring
// isAssistantSession, so revoked or partially loaded guest workers remain bound to their session.
func (n Assistants[H]) RuntimeWorkerSessionInLine(line []int, h *H, parent func(int) (int, error)) (string, *H, bool) {
	if len(line) == 0 {
		return "", nil, false
	}
	hPID := n.runtimePID(h)
	roots := map[int]string{}
	hosts := map[int]*H{}
	for _, w := range n.runtimes.WorkerSnapshot(true, true, nil) {
		if h != nil && w.host != h && (hPID <= 0 || w.runtimePID != hPID) {
			continue
		}
		if w.Valid(parent) && w.session != "" {
			if _, exists := roots[w.pid]; !exists {
				roots[w.pid] = w.session
				hosts[w.pid] = w.host
			}
		}
	}
	if len(roots) == 0 {
		return "", nil, false
	}
	for _, pid := range line {
		if id, ok := roots[pid]; ok {
			return id, hosts[pid], true
		}
	}
	return "", nil, false
}

// RuntimeWorkerCaller: the process at the other end of c is session's own, when runtime rt reported the worker that
// runs it (runtime.assistant_pids, verified): one of the worker's descendants. Another process of rt's (an Agent's
// chat, another assistant conversation) does not get to name it. Without a report for session, or where the system
// does not tell who is at the other end (localrpc.ErrNoPeer), the runtime's word stands, as in MCPAssistantOf.
func (n Assistants[H]) RuntimeWorkerCaller(c net.Conn, rt *H, session string) bool {
	matched := false
	var line []int
	for _, w := range n.runtimes.WorkerSnapshot(false, true, nil) {
		if w.host != rt || w.session != session {
			continue
		}
		if !matched {
			pid, err := localrpc.PeerPID(c)
			if errors.Is(err, localrpc.ErrNoPeer) {
				return true
			}
			if err != nil {
				return false
			}
			line = Lineage(pid, procinfo.Parent)
			matched = true
		}
		if slices.Contains(line, w.pid) {
			return true
		}
	}
	return !matched
}

// RuntimeCallerImpersonates: the process at the other end of c descends from an assistant worker runtime rt reported
// (runtime.assistant_pids, verified) for a conversation other than session, and from none of session's own: one
// conversation's process naming another's session. Without reported workers, without the caller's pid (localrpc.ErrNoPeer) or
// when no reported worker is its ancestor, nothing says it is another conversation's, and the runtime's word stands.
func (n Assistants[H]) RuntimeCallerImpersonates(c net.Conn, rt *H, session string) bool {
	if rt == nil {
		return false
	}
	workers := n.runtimes.WorkerSnapshot(true, true, nil)
	if len(workers) == 0 {
		return false
	}
	pid, err := localrpc.PeerPID(c)
	if err != nil {
		return false
	}
	validWorkers := make([]Worker[H], 0, len(workers))
	for _, w := range workers {
		if w.Valid(procinfo.Parent) {
			validWorkers = append(validWorkers, w)
		}
	}
	return n.OtherAssistantWorker(validWorkers, rt, session, Lineage(pid, procinfo.Parent), func(worker string) bool {
		return worker == session || n.sessions.CanonicalSession(worker) == n.sessions.CanonicalSession(session)
	})
}

// otherAssistantWorker: the nearest tracked worker of rt's in line (a caller and its ancestors) runs a
// conversation other than session (same tells a worker's session is session's).
func (n Assistants[H]) OtherAssistantWorker(workers []Worker[H], rt *H, session string, line []int, same func(worker string) bool) bool {
	entries := make([]runtimeextras.AssistantWorkerEntry, len(workers))
	for i, w := range workers {
		entries[i] = runtimeextras.NewAssistantWorkerEntry(w.host, w.pid, w.runtimePID, w.session)
	}
	return runtimeextras.OtherAssistantWorker(entries, rt, n.runtimePID(rt), line, same)
}

// assistantSession: session is the one a process this node runs for the assistant goes to the hub with.
func (n Assistants[H]) assistantSession(session string) bool {
	for _, id := range n.LocalAssistantRoots() {
		if id == session {
			return true
		}
	}
	return false
}

// RuntimeMayName: session, named by a process of runtime h (one that runs assistant conversations), can be one of
// them: not one this node runs itself, and, once a runtime lists it, h's assistant conversation (RuntimeAssistantChat).
// One no runtime lists yet passes if it is shaped like a runtime's: a runtime's chat lists the tools as it starts,
// before the runtime lists it (integrations/antigravity).
func (n Assistants[H]) RuntimeMayName(h *H, session string) bool {
	if n.assistantSession(session) {
		return false
	}
	if isGuest, _, _, _, _ := n.guests.Resolve(session, ""); isGuest {
		return n.sessions.RuntimeSessionID(session) && h != nil && n.sessions.RuntimeSupportsGuest(h) && n.owns(h, session)
	}
	if _, known := n.runtimes.SessionOwner(session); known {
		return n.RuntimeAssistantChat(h, session)
	}
	return n.sessions.RuntimeSessionID(session)
}

// RuntimeAssistantChat: session is an assistant conversation that runtime h, one that runs them (caps.assistant), has.
func (n Assistants[H]) RuntimeAssistantChat(h *H, session string) bool {
	if h == nil || !n.supportsAssistant(h) || !n.owns(h, session) || !n.sessions.Carries(session) {
		return false
	}
	if isGuest, _, _, _, _ := n.guests.Resolve(session, ""); isGuest && !n.sessions.RuntimeSupportsGuest(h) {
		return false
	}
	return true
}
