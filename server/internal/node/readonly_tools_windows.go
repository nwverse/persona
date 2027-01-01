//go:build windows

package node

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unsafe"

	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/secgate/readonlyreport"
	toolgate "github.com/nwverse/persona/server/internal/node/secgate/tools"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodecmd/localrpc"
	"github.com/nwverse/persona/server/internal/proto"
	"golang.org/x/sys/windows"
)

// A seam for testing unknown restricted tokens without modifying OS accounts.
var readonlyPeerRestrictedSIDs = peerRestrictedSIDs

func refreshReadonlySocket(ctx context.Context, n *Node, owner *socketOwner, path string) {
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		var last *socketBinding
		granted := map[string]string{}
		for ctx.Err() == nil {
			binding := owner.binding(path)
			if binding != last {
				clear(granted)
				last = binding
			}
			if binding != nil {
				refreshReadonlyGrants(ctx, n, owner, binding, granted)
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
}

func refreshReadonlyGrants(ctx context.Context, n *Node, owner *socketOwner, binding *socketBinding, granted map[string]string) {
	for _, home := range n.readonlySocketHomes() {
		sid, err := readonlyreport.CodexSID(home)
		if err != nil || granted[home] == sid.String() {
			continue
		}
		err = owner.write(ctx, 0, func() error {
			if owner.endpoints[binding.path].binding != binding || !binding.matchesPath() {
				return net.ErrClosed
			}
			return readonlyreport.AllowReadonlyCodexSocket(binding.path, home)
		})
		switch {
		case err == nil:
			granted[home] = sid.String()
		case errors.Is(err, net.ErrClosed), ctx.Err() != nil:
			return
		case !errors.Is(err, link.ErrLocked):
			n.logf("read-only Codex socket capability: %v", err)
		}
	}
}

// Inspect local homes associated with current panes, excluding historical and
// network inventories. This work never runs on the node startup path.
func (n *Node) readonlySocketHomes() []string {
	homes := []string{n.codexHome()}
	if r := n.codexPool; r != nil {
		for _, home := range r.BoundHomes() {
			if len(homes) == 16 {
				break
			}
			if !slices.Contains(homes, home) {
				homes = append(homes, home)
			}
		}
	}
	return slices.DeleteFunc(homes, func(home string) bool { return !filepath.IsAbs(home) || strings.HasPrefix(home, `\\`) })
}

// Inspect the OS token before interpreting HTTP, hooks, tunnels or node commands.
func (n *Node) restrictReadonlySocket(ctx context.Context, c net.Conn) bool {
	restricted, err := readonlySocketRestricted(c)
	if err != nil {
		return true
	}
	if restricted {
		n.serveReadonlyTool(ctx, c)
		return true
	}
	return false
}

func readonlySocketRestricted(c net.Conn) (bool, error) {
	pid, err := peer.SocketPeerPID(c)
	if err != nil {
		return false, err
	}
	sids, err := readonlyPeerRestrictedSIDs(pid)
	if err != nil {
		return false, err
	}
	// An old socket ACL can outlive the capability inventory across exec or a
	// home change. Unknown restricted tokens must never reach the full protocol.
	return len(sids) > 0, nil
}

func (n *Node) submitPlatformWorkerReport(ctx context.Context, c net.Conn, req sockRequest) (proto.ToolResult, bool) {
	pid, err := peer.SocketPeerPID(c)
	if err != nil {
		return reportRefused(), true
	}
	session, pane, thread := n.readonlyAgentBinding(pid, req)
	if session == "" {
		return reportRefused(), true
	}
	return n.acceptWorkerReport(ctx, session, pane, thread, req.OpID, req.Args), true
}

func (n *Node) readonlyAgentCaller(pid int, req sockRequest) string {
	session, _, _ := n.readonlyAgentBinding(pid, req)
	return session
}

// Ownership comes from the kernel peer and a discovered, still-current Codex
// process for the same pane and thread, never from the request's environment.
func (n *Node) readonlyAgentBinding(pid int, req sockRequest) (session, pane, thread string) {
	if pid <= 1 || n.codexPool == nil {
		return "", "", ""
	}
	type root struct {
		pane, start string
		pid         int
	}
	var roots []root
	pids, starts := n.codexPool.PaneProcesses()
	for pane, pid := range pids {
		roots = append(roots, root{pane, starts[pane], pid})
	}
	for _, ancestor := range readonlyProcessLineage(pid) {
		for _, root := range roots {
			if root.pid != ancestor || root.start == "" || procStartMarkOf(root.pid) != root.start {
				continue
			}
			id := n.PaneCaller(root.pane)
			if id == "" || n.isAssistantSession(id) ||
				(req.CodexThreadID != "" && !n.agentCallers().CodexSessionMatchesThread(id, req.CodexThreadID)) ||
				(req.Pane != "" && req.Pane != root.pane) {
				return "", "", ""
			}
			if req.CodexThreadID != "" && n.agentCallers().TaskCodexCaller(req.CodexThreadID) == id {
				return id, "", req.CodexThreadID
			}
			return id, root.pane, ""
		}
	}
	return "", "", ""
}

func (n *Node) serveReadonlyTool(ctx context.Context, c net.Conn) {
	nodeclient.ServeReadonlyToolConn(ctx, c, n.ownPane, peer.SocketPeerPID, n.readonlyAgentBinding, n.acceptWorkerReport, n.toolCLI().Call)
}

// peerRestrictedSIDs reads the peer's primary token, never request metadata or
// process environment. A failed query cannot grant the general node protocol.
func peerRestrictedSIDs(pid int) ([]string, error) {
	p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(p)
	var token windows.Token
	if err := windows.OpenProcessToken(p, windows.TOKEN_QUERY, &token); err != nil {
		return nil, err
	}
	defer token.Close()
	var size uint32
	err = windows.GetTokenInformation(token, windows.TokenRestrictedSids, nil, 0, &size)
	if err != windows.ERROR_INSUFFICIENT_BUFFER || size == 0 || size > 64<<10 {
		return nil, fmt.Errorf("restricted token size: %v", err)
	}
	buf := make([]byte, size)
	if err := windows.GetTokenInformation(token, windows.TokenRestrictedSids, &buf[0], size, &size); err != nil {
		return nil, err
	}
	groups := (*windows.Tokengroups)(unsafe.Pointer(&buf[0]))
	var sids []string
	for _, group := range groups.AllGroups() {
		sids = append(sids, group.Sid.String())
	}
	runtime.KeepAlive(buf)
	return sids, nil
}

func readonlyProcessLineage(pid int) []int {
	parent := hooks.ParentLookup(procStartMarkOf, localrpc.ErrNoPeer)
	if parent == nil {
		return nil
	}
	return toolgate.Lineage(pid, parent)
}
