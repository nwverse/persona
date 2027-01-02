package node

import (
	"context"
	"encoding/json"
	"net"

	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	toolgate "github.com/nwverse/persona/server/internal/node/secgate/tools"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Node) toolCLI() toolgate.CLI[runtimeowner.Conn] {
	transport := portSources{n}
	return toolgate.NewCLI(n.agentCallers(), n.catalog(), &n.preparations, n.home, callerTools, toolMailSaveAttachment, portSources{n}, portSources{n}, transport, transport)
}

func (s portSources) DesktopIdentity(ctx context.Context, line []int, req sockRequest) (string, string, bool) {
	auth := s.n.authorizeDesktopCaller(ctx, line, req, req.SessionID, "cli")
	return auth.sessionID, auth.refusalMsg, auth.isDesktop
}

func (s portSources) CallerDirectory(c net.Conn, id string) string { return s.n.mcpCallerCwd(c, id) }
func (s portSources) GuestPeer(c net.Conn) bool                    { return s.n.guestCaller(c) }
func (s portSources) AwaitStateLoaded(ctx context.Context) error   { return s.n.awaitStateLoaded(ctx) }

func (h portSources) WorkerTarget(id string) (bool, string) {
	return h.n.workerReportAllowed(id), h.n.reportTodo(id)
}

func (h portSources) QueueReport(ctx context.Context, session, thread string, req sockRequest, fallback proto.ToolResult) proto.ToolResult {
	return h.n.queueCLIReport(ctx, session, thread, req, fallback)
}

func (h portSources) SaveAttachment(ctx context.Context, args json.RawMessage, session string) proto.ToolResult {
	return h.n.saveMailAttachment(ctx, args, session, true, false)
}

// SendTool supplies socket provenance and strips views against the same owner
// even if the session changes hands while the hub is replying.
func (h portSources) SendTool(ctx context.Context, c net.Conn, req sockRequest, session string, params map[string]any) (proto.ToolResult, error) {
	n := h.n
	n.putMCPCallerCwd(c, params, session)
	n.putSourcePermission(c, params, session, req.Name, req.Args)
	owner := n.captureToolViewOwner(session)
	var res proto.ToolResult
	if err := n.peer.Call(ctx, "mcp.call", params, &res); err != nil {
		return res, err
	}
	n.stripToolViewsForOwner(owner, req.Name, &res)
	return res, nil
}
