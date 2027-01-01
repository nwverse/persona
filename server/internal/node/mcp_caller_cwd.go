package node

import (
	"net"
	"slices"

	"github.com/nwverse/persona/server/internal/node/localext"
	toolgate "github.com/nwverse/persona/server/internal/node/secgate/tools"
	"github.com/nwverse/persona/server/internal/nodecmd/localrpc"
)

// putMCPCallerCwd attests only the launch directory of a process this node owns.
// A session name, runtime row, hook cwd or tool argument cannot supply it.
func (n *Node) putMCPCallerCwd(c net.Conn, params map[string]any, session string) {
	if cwd := n.mcpCallerCwd(c, session); cwd != "" {
		params["caller_cwd"] = cwd
	}
}

func (n *Node) mcpCallerCwd(c net.Conn, session string) string {
	pid, err := localrpc.PeerPID(c)
	if err != nil {
		return ""
	}
	return n.mcpCallerCwdIn(toolgate.Lineage(pid, parentPID), session)
}

func (n *Node) mcpCallerCwdIn(pids []int, session string) string {
	if session == "" {
		return ""
	}
	roots := localext.NewCallerRoots()
	for _, r := range n.Assistants().PIDRoots() {
		roots.AddProcess(r)
	}
	n.cursor.roots.CollectCallerRoots(n.cursorACPEnabled(), func(pid int, sid, cwd, start string) {
		if start == "" || procStartMarkOf(pid) == start {
			roots.PutIfAbsent(pid, sid, cwd)
		}
	})
	for _, w := range n.runtimes.AllAssistantWorkers() {
		lineageOK := slices.Contains(pids, w.PID()) && w.Identity().Valid(parentPID)
		bound := !w.Closed() && !w.Revoked() && lineageOK && n.assistantCallers().RuntimeWorkerBoundToSession(w.Host(), w.Session())
		roots.AddRuntimeWorker(w.PID(), w.Session(), lineageOK, bound, func() string { return n.recordedRuntimeSessionCwd(w.Session()) })
	}
	return roots.Resolve(pids, session, func(key string) string {
		return n.canonicalAssistantSession(n.resolveAssistantKey(key))
	})
}
