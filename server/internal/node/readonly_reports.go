package node

import (
	"context"
	"encoding/json"
	"os"
	"runtime"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/launchhook"
	"github.com/nwverse/persona/server/internal/node/secgate/readonlyreport"
	"github.com/nwverse/persona/server/internal/proto"
)

func readonlyReportArgs(binary string) []string { return readonlyreport.Args(binary) }

func (n *Node) readonlyReportsReasonOn(goos, launcher string, argv []string, mode string) string {
	managed, _ := n.managedLauncher(launcher)
	return readonlyreport.UnavailableReason(goos, codexModeIsReadOnly(mode), n.bin,
		codexOnRemote(argv), codexOnRemote(managed.Args), launchhook.Configured(os.Environ()))
}

func (n *Node) localReadonlyReports(launcher string, argv []string, mode string) bool {
	return n.readonlyReportsReasonOn(runtime.GOOS, launcher, argv, mode) == ""
}

func (n *Node) readonlyRegistryLocked() *readonlyreport.Registry {
	if n.readonlyReports == nil {
		n.readonlyReports = readonlyreport.New()
	}
	return n.readonlyReports
}

func (n *Node) readonlyPresenceLocked() readonlyreport.Presence {
	waiting := func(pane string) string {
		if w := n.codexWaiting[pane]; w != nil {
			return w.id
		}
		return ""
	}
	ready := readonlyreport.PresenceReady(n.state != nil && n.state.isLoading(), n.stateReady, n.agentsCommitted,
		len(n.agents), len(n.codexWaiting), len(n.codexStarting))
	return readonlyreport.BuildPresenceWithWaiting(n.panes, n.agents, n.codexStarting, waiting, ready)
}

func (n *Node) issueReadonlyReports() (string, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.readonlyRegistryLocked().Issue(n.bin, n.readonlyPresenceLocked())
}

func (n *Node) bindReadonlyReports(token, pane, session string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if token == "" || pane == "" || session == "" || n.panes[pane] != session {
		return
	}
	n.readonlyRegistryLocked().Bind(token, pane, session, n.codexWaiting[pane] != nil)
}

func (n *Node) releaseReadonlyReports() {
	n.mu.Lock()
	reg := n.readonlyReports
	n.mu.Unlock()
	reg.RevokeAllOwned()
}

func (n *Node) revokeExitedReadonlyReportsLocked() {
	if n.readonlyReports != nil {
		n.readonlyReports.Prune(n.readonlyPresenceLocked())
	}
}

func (n *Node) readonlyReportSocketRPC(ctx context.Context, req sockRequest, peerPID int) any {
	n.mu.Lock()
	reg, bin := n.readonlyReports, n.bin
	n.mu.Unlock()
	if reg == nil || !reg.PeerTrusted(req.ReadonlyReportToken, peerPID, bin, processExecPath, updateProcessArgv) {
		return readonlyreport.FailureResult(req.Kind, readonlyreport.PeerRefusalMessage)
	}
	return n.readonlyReportRPC(ctx, req)
}

func (n *Node) readonlyReportRPC(ctx context.Context, req sockRequest) any {
	return readonlyreport.HandleRPC(ctx,
		readonlyreport.NewRPCRequest(req.Kind, req.Name, req.ReadonlyReportToken, req.Args, req.Input, req.Guest, req.OpID),
		readonlyReportHost{n})
}

type readonlyReportHost struct{ n *Node }

func (h readonlyReportHost) Check(token, kind string) (readonlyreport.GrantView, string, string) {
	n := h.n
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.readonlyReports == nil {
		return readonlyreport.GrantView{}, readonlyreport.StatusMissing, "invalid read-only report grant"
	}
	return n.readonlyReports.Access(token, n.readonlyPresenceLocked(), kind)
}

func (h readonlyReportHost) Discover(ctx context.Context, input json.RawMessage, session string, guest bool) (assistantwire.MCPToolsReply, error) {
	return h.n.discoverMCP(ctx, mcpToolsParams(input, session, false, guest))
}

func (h readonlyReportHost) GuestOf(session string) bool { return h.n.guestOf(session) != nil }

func (h readonlyReportHost) AcceptReport(ctx context.Context, session, pane, opID string, args json.RawMessage, guest bool) any {
	if guest {
		return reportRefused()
	}
	return h.n.acceptWorkerReport(ctx, session, pane, "", opID, args)
}

func (h readonlyReportHost) CallTool(ctx context.Context, name, session string, guest bool, args json.RawMessage) proto.ToolResult {
	var res proto.ToolResult
	params := map[string]any{"name": name, "args": args, "session_id": session, "assistant": false, "guest": guest}
	tvOwner := h.n.captureToolViewOwner(session)
	if err := h.n.peer.Call(ctx, "mcp.call", params, &res); err != nil {
		return proto.TextResult("Persona hub error: "+err.Error(), true)
	}
	h.n.stripToolViewsForOwner(tvOwner, name, &res)
	return res
}
