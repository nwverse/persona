package node

import (
	"context"
	"encoding/json"
	"net"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/node/secgate/readonlyreport"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Node) reports() readonlyreport.Access {
	return n.reportGrants.Access(&n.panes, n, n.hosts).OnConnection(n.serveCtx, n.state, n.stateReady)
}
func (n *Node) ReportBinary() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.bin
}

func (n *Node) codexPublicForPane(pane, raw string) string {
	return readonlyreport.CodexPanePublicID(pane, raw, n.codexPool == nil, n.identityReader().LegacyHome(), n.home, n.codexPaneHome, func(id string) (string, string, bool) {
		src, ok := n.codexPool.Source(id)
		return src.Home(), src.Thread(), ok
	}, n.codexPool.PublicID, n.codexRolloutHomes, func(home, raw string) bool { return codexhistory.RolloutPath(home, raw) != "" })
}

// CodexSessionOf is the public ID of the session a Codex row runs. It locks the Codex registry and may look for files.
func (n *Node) CodexSessionOf(id string, a host.Agent) string {
	return readonlyreport.ResolveCodexSession(id, a, func(pub, raw string) bool { src, ok := n.codexPool.Source(pub); return ok && src.Thread() == raw }, n.codexPublicForPane)
}

func (n *Node) reissueReadonlyReportsFor(ctx context.Context, c net.Conn, req sockRequest) map[string]any {
	if n.guestOrUnloadedAssistantSockCaller(ctx, c) {
		return map[string]any{"error": hooks.ScriptRefusal}
	}
	if refused := n.launchKeyRefusal(req); refused != nil {
		return refused
	}
	return n.reports().Reissue(req.SessionID, n.ownPane(req.Pane), n.reportLaunch(), n.codexArgv)
}

func (h portSources) Discover(ctx context.Context, input json.RawMessage, session string, guest bool) (assistantwire.MCPToolsReply, error) {
	params := localext.Query(input, session, false, guest)
	params.ToolSet = assistantwire.ReadonlyReportsToolSet
	return h.n.catalog().Discover(ctx, params)
}
func (h portSources) GuestOf(session string) bool { return h.n.guests(nil).Tools(session) != nil }
func (h portSources) AcceptReport(ctx context.Context, session, pane, opID string, args json.RawMessage, guest bool) proto.ToolResult {
	if guest {
		return reportRefused()
	}
	return h.n.AcceptWorkerReport(ctx, session, pane, "", opID, args)
}
func (h portSources) CallTool(ctx context.Context, name, session string, guest bool, args json.RawMessage) proto.ToolResult {
	n := h.n
	var res proto.ToolResult
	tvOwner := n.captureToolViewOwner(session)
	if err := n.peer.Call(ctx, "mcp.call", map[string]any{"name": name, "args": args, "session_id": session, "assistant": false, "guest": guest}, &res); err != nil {
		return proto.TextResult("Persona hub error: "+err.Error(), true)
	}
	n.stripToolViewsForOwner(tvOwner, name, &res)
	return res
}

func (n *Node) reportProcesses() readonlyreport.Processes {
	return readonlyreport.NewProcesses(n.codexPool, n, n.agentCallers(), assistantRuntimeDriver{n})
}

func (n *Node) serveReadonlyTool(ctx context.Context, c net.Conn) {
	nodeclient.ServeReadonlyToolConn(ctx, c, n.ownPane, peer.SocketPeerPID, n.reportProcesses().Binding, n.AcceptWorkerReport, n.toolCLI().Call)
}
