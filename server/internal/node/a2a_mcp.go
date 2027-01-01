package node

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/node/localext/agentbrowsermcp"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/proto"
)

// A local runtime can give its provider process a narrowly scoped MCP ticket.
// Providers discover tools during startup. Calls require a session owned by
// the runtime that issued the ticket.
func (rh *RuntimeHost) a2aMCPToken(h *runtimeowner.Conn, params json.RawMessage) (any, error) {
	n := rh.current()
	return agentbrowsermcp.MintA2AToken(params, h.ID(), h.IsDaemon(), n != nil, func(id string) error { return n.allowRuntimeToken(h, id) })
}

// agentBrowserMCPToken mints the separate, default-off read-only browser ticket scope.
func (rh *RuntimeHost) agentBrowserMCPToken(h *runtimeowner.Conn, params json.RawMessage) (any, error) {
	n := rh.current()
	if n == nil {
		return nil, errors.New("agent browser MCP is temporarily unavailable")
	}
	_, _, dir := n.runtimePaths()
	return agentbrowsermcp.GateFor(dir).MintBrowserTicket(h.ID(), h.IsDaemon(), params, func(id string) error { return n.allowRuntimeToken(h, id) })
}

func (n *Node) scopedA2AMCP(ctx context.Context, req sockRequest) any {
	list := req.Kind == "mcp.tools"
	unavailable := func() any {
		if list {
			return map[string]any{"tools": []proto.Tool{}}
		}
		return proto.TextResult("A2A requires the runtime to own this session", true)
	}
	runtimeID, ok := agentbrowsermcp.VerifyA2AToken(req.A2AToken, req.SessionID)
	if !ok || n.runtimes == nil {
		return unavailable()
	}
	h := n.runtimes.Runtime(runtimeID)
	owner, _, known := n.runtimes.Belongs(req.SessionID)
	if list && (h == nil || n.peer == nil) {
		return map[string]any{"error": "A2A is temporarily unavailable"}
	}
	if h == nil || n.peer == nil || h.IsDaemon() || owner != h && (known || !list) {
		return unavailable()
	}
	if err := n.awaitStateLoaded(ctx); err != nil {
		return unavailable()
	}
	isGuest, _, _, _, _ := n.guests(nil).Resolve(req.SessionID, "")
	guest := req.Guest || isGuest
	if guest {
		// Guest sessions never expose owner A2A MCP tools or call owner A2A endpoints.
		return unavailable()
	}
	if list {
		// During startup, the Manager can list declarations from machine enrollment.
		session := req.SessionID
		if owner == nil {
			session = ""
		}
		res, err := n.catalog().Discover(ctx, localext.Query(req.Input, session, false, guest))
		if err != nil || res.Error != "" {
			return map[string]any{"error": "A2A is temporarily unavailable"}
		}
		tools := slices.DeleteFunc(res.Tools, func(t proto.Tool) bool {
			return !assistantwire.IsA2ATool(t.Name) && t.Name != assistantwire.ExpandEventTool
		})
		if tools == nil {
			tools = []proto.Tool{}
		}
		return map[string]any{"tools": tools, "session": session, "revision": res.Revision, "unchanged": res.Unchanged}
	}
	if !assistantwire.IsA2ATool(req.Name) && req.Name != assistantwire.ExpandEventTool {
		return proto.TextResult("This MCP server exposes only A2A tools", true)
	}
	meta := map[string]any{"session_id": req.SessionID, "guest": guest, "name": req.Name, "args": req.Args}
	if req.Name == assistantwire.ExpandEventTool {
		meta["verified_event_caller"] = true
	}
	var res proto.ToolResult
	tvOwner := n.captureToolViewOwner(req.SessionID)
	if err := n.peer.Call(ctx, "mcp.call", meta, &res); err != nil {
		return proto.TextResult("A2A is temporarily unavailable", true)
	}
	n.stripToolViewsForOwner(tvOwner, req.Name, &res)
	return res
}

// scopedAgentBrowserMCP answers the read-only agent browser MCP surface for a verified ticket.
func (n *Node) scopedAgentBrowserMCP(ctx context.Context, req sockRequest) any {
	gate := agentbrowsermcp.GateFor(n.dir)
	in := agentbrowsermcp.NewIncoming(req.Kind, req.SessionID, req.Guest, req.AgentBrowserToken, req.Name, req.Args)
	return gate.Serve(ctx, in, agentbrowsermcp.NewHost(nil, n.runtimes,
		func(sessionID string) bool { guest, _, _, _, _ := n.guests(nil).Resolve(sessionID, ""); return guest },
		n.awaitStateLoaded, n.peer, nil))
}

func (n *Node) allowRuntimeToken(h *runtimeowner.Conn, id string) error {
	loading := n.state != nil && !n.RecordsLoaded()
	return agentbrowsermcp.AllowRuntimeToken(loading,
		func() bool { guest, _, _, _, _ := n.guests(nil).Resolve(id, ""); return guest },
		func() bool { return n.runtimeMayAsk(context.Background(), h, id, false) })
}
