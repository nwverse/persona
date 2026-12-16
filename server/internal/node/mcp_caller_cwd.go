package node

import (
	"net"

	"github.com/nwverse/persona/server/internal/node/localext"
)

// putMCPCallerCwd attests only the launch directory of a process this node owns.
// A session name, runtime row, hook cwd or tool argument cannot supply it.
func (n *Node) putMCPCallerCwd(c net.Conn, params map[string]any, session string) {
	if cwd := n.mcpCallerCwd(c, session); cwd != "" {
		params["caller_cwd"] = cwd
	}
}

func (n *Node) mcpCallerCwd(c net.Conn, session string) string {
	pid, err := peerPID(c)
	if err != nil {
		return ""
	}
	return n.mcpCallerCwdIn(lineage(pid, parentPID), session)
}

func (n *Node) mcpCallerCwdIn(pids []int, session string) string {
	if session == "" {
		return ""
	}
	roots := map[int]localext.CallerRoot{}
	type cursorCaller struct{ session, cwd, start string }
	var cursorRoots map[int]cursorCaller
	n.mu.Lock()
	add := func(id string, p *assistantProc) {
		if p == nil || p.cmd == nil || p.cmd.Process == nil {
			return
		}
		select {
		case <-p.exited:
			return
		default:
		}
		if id == "" && p.cx != nil {
			id = p.cx.key
		}
		if id != "" {
			roots[p.cmd.Process.Pid] = localext.NewCallerRoot(id, p.cwd)
		}
	}
	for id, p := range n.processes.Active() {
		add(id, p)
	}
	for _, p := range n.processes.Keys() {
		if p != nil {
			add(p.id, p)
		}
	}
	if n.spare != nil {
		add(n.spare.id, n.spare)
	}
	if n.cursorAssistantPoCActive() {
		for pid, r := range n.cursorAssistantRoots {
			if pid <= 1 || r.sessionID == "" || r.cwd == "" || r.alive == nil || !r.alive() {
				continue
			}
			if _, exists := roots[pid]; !exists {
				if cursorRoots == nil {
					cursorRoots = map[int]cursorCaller{}
				}
				cursorRoots[pid] = cursorCaller{r.sessionID, r.cwd, r.start}
			}
		}
	}
	n.mu.Unlock()
	for pid, r := range cursorRoots {
		if r.start != "" && procStartMarkOf(pid) != r.start {
			continue
		}
		roots[pid] = localext.NewCallerRoot(r.session, r.cwd)
	}
	return localext.ResolveCallerCwd(pids, roots, session, func(key string) string {
		return n.canonicalAssistantSession(n.resolveAssistantKey(key))
	})
}
