package tools

import (
	"cmp"
	"context"
	"encoding/json"
	"net"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodecmd/localrpc"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/proto"
)

// CLIPeers reports the identity established by the local socket and desktop owners.
type CLIPeers interface {
	DesktopIdentity(context.Context, []int, nodeclient.Request) (session, refusal string, desktop bool)
	CallerDirectory(net.Conn, string) string
}

type CLISessions interface {
	AwaitStateLoaded(context.Context) error
	GuestPeer(net.Conn) bool
}

// The outbox owns admission and delivery of worker reports.
type Reports interface {
	WorkerTarget(string) (allowed bool, todo string)
	QueueReport(context.Context, string, string, nodeclient.Request, proto.ToolResult) proto.ToolResult
}

// Delivery only sees calls the gate has admitted.
type Delivery interface {
	SaveAttachment(context.Context, json.RawMessage, string) proto.ToolResult
	SendTool(context.Context, net.Conn, nodeclient.Request, string, map[string]any) (proto.ToolResult, error)
}

type CLI[H any] struct {
	agents       Agents[H]
	catalog      Catalog
	preparations *Preparations
	home         string
	callerTools  []string
	attachment   string
	peers        CLIPeers
	sessionData  CLISessions
	reports      Reports
	delivery     Delivery
}

func NewCLI[H any](agents Agents[H], catalog Catalog, prepared *Preparations, home string, names []string, attachment string, peers CLIPeers, sessions CLISessions, reports Reports, delivery Delivery) CLI[H] {
	return CLI[H]{agents, catalog, prepared, home, names, attachment, peers, sessions, reports, delivery}
}

// Call runs one of an Agent's own tools (callerTools) as the Agent its pane or Codex thread names, or a connector
// call as the assistant's. The Agent's tools go to the hub as an Agent's call (assistant false), as `personad mcp`
// sends them for the same pane (hooks.go mcpCaller): the hub decides each one for that session (a task leader's
// task_plan, the decisions of the Agent's own to-do, …). A call that names no known Agent session gets the assistant's
// check below, unchanged; no Agent-side exception grants connector access.
func (n CLI[H]) Call(ctx context.Context, c net.Conn, req nodeclient.Request) proto.ToolResult {
	if err := n.sessionData.AwaitStateLoaded(ctx); err != nil || n.agents.workers.ClosedRuntimeWorkerCaller(c) {
		return Denied()
	}
	boundAsst, isAsstCaller := n.agents.workers.AssistantCaller(c)
	if !isAsstCaller && n.sessionData.GuestPeer(c) {
		return Denied()
	}
	if !isAsstCaller && c != nil {
		if pid, err := localrpc.PeerPID(c); err == nil {
			if id, refusal, desktop := n.peers.DesktopIdentity(ctx, Lineage(pid, procinfo.Parent), req); desktop {
				if id == "" {
					return proto.ErrorResult(proto.ToolErrorUnavailable, refusal, 0)
				}
				return n.callSession(ctx, c, req, id, false, false, true)
			}
		}
	}
	if slices.Contains(n.callerTools, req.Name) {
		session, t3Codex, assistant := "", "", false
		if isAsstCaller {
			// Check OS-verified assistant lineage before cliAgentCaller so an assistant or origin:inbox
			// worker can never spoof another pane or Codex thread via request parameters. Non-A2A agent
			// callerTools (task_plan, todo_decisions, …) stay unrouted here so they hit the assistant
			// refusal below (#12096) instead of borrowing a forged pane.
			if isVerifiedCLITool(req.Name) {
				session, assistant = n.agents.A2ACaller(ctx, c, req, "")
				if session == "" {
					return proto.ErrorResult(proto.ToolErrorUnavailable, runtimeextras.VerifiedSessionRequiredMsg(req.Name), 0)
				}
				if assistant && req.Name == assistantwire.ArtifactToolName {
					session = n.agents.workers.sessions.CanonicalSession(session)
				}
			}
		} else {
			session = n.agents.CLIAgentCaller(req)
			if isVerifiedCLITool(req.Name) {
				claimed := req.SessionID
				if claimed == "" && req.CodexThreadID != "" {
					claimed = session
				}
				session, assistant = n.agents.A2ACaller(ctx, c, req, claimed)
				if session == "" {
					return proto.ErrorResult(proto.ToolErrorUnavailable, runtimeextras.VerifiedSessionRequiredMsg(req.Name), 0)
				}
			} else if line := PeerLineage(c); len(line) > 0 {
				if t3, inT3 := n.agents.T3CodeCodexCaller(line, procinfo.Parent, req); inT3 {
					session = t3
					if t3 != "" {
						t3Codex = cmp.Or(req.CodexThreadID, n.agents.OutermostCodexThread(line))
					}
				} else if session == "" {
					var inRuntime bool
					if session, inRuntime = n.agents.RuntimeAgentCaller(line, req, ""); !inRuntime {
						session = n.agents.RuntimeClaudeCaller(line, req.Name == "report_to_supervisor" && req.CodexThreadID == "" && req.SessionID == "")
					}
				}
			}
		}
		if session != "" {
			res := n.callSession(ctx, c, req, session, assistant, isAsstCaller, false)
			if t3Codex != "" && req.Name == "report_to_supervisor" && localrpc.SameUser(c) && res.IsError && (res.ErrorKind == proto.ToolErrorUnavailable || res.ErrorKind == proto.ToolErrorRateLimited) {
				return n.reports.QueueReport(ctx, session, t3Codex, req, res)
			}
			return res
		}
		if req.Name == "task_spawn" {
			return proto.ErrorResult(proto.ToolErrorUnavailable, "task_spawn is not available: no Agent session is known for this pane or Codex thread", 0)
		}
	}
	if !isAsstCaller && strings.HasPrefix(req.Name, "onepassword_") {
		return proto.ErrorResult(proto.ToolErrorUnavailable, req.Name+" is not an available 1Password tool; use onepassword_vaults, onepassword_search, onepassword_item, or personad tool secret_store --from-file -", 0)
	}
	if !isAsstCaller {
		msg := "这个命令只能在助手的对话里用：这个进程不是 Persona 为助手起的" // i18n-ignore: existing CLI refusal text
		switch req.Name {
		case "kb_get", "kb_list", "kb_search", "kb_graph", "kb_relations", "kb_update":
			if id, assistant := n.agents.A2ACaller(ctx, c, req, ""); !assistant && n.hasWorkerTarget(id) {
				msg += `. Changing arguments won't help. Don't retry. Use personad tool kb_agent_search '{"query":"Why was rollout paused?"}' with one sentence (256 bytes max). Omit scope to search shared memory by meaning and get summary excerpts when enabled. For kb_agent_read, set path only to a value returned in paths. Ask your supervisor for missing material or updates.`
			}
		}
		return proto.ErrorResult(proto.ToolErrorUnavailable, msg, 0)
	}
	session := boundAsst
	if err := n.sessionData.AwaitStateLoaded(ctx); err != nil {
		return Denied()
	}
	if isGuest, _, _, _, _ := n.agents.workers.guests.Resolve(session, n.peers.CallerDirectory(c, session)); isGuest {
		return Denied()
	}
	ref, registered := n.agents.workers.processes.Current(session)
	cwd := ""
	if registered {
		if idn, _ := n.agents.workers.processes.Read(ref); idn.Cwd != "" {
			cwd = idn.Cwd
		}
	}
	if !registered {
		if st, ok := n.catalog.records.Get(session); ok && st.Cwd() != "" {
			cwd = st.Cwd()
		} else if dir, _, _ := n.agents.local.GuestLocation(session, false); dir != "" {
			cwd = dir
		} else if n.agents.workers.sessions.Carries(session) {
			cwd = identity.AssistantDir(n.home)
		}
	}
	if !n.preparations.MayCall(cwd, req.Name) {
		return proto.ErrorResult(proto.ToolErrorUnavailable, req.Name+" is not available: the command line calls only the tools of the hub's connectors that are signed in", 0)
	}
	if req.Name == n.attachment { // writes on this machine (mailattachment.go)
		return n.delivery.SaveAttachment(ctx, req.Args, session)
	}
	if n.catalog.peer == nil {
		return proto.ErrorResult(proto.ToolErrorUnavailable, "Persona hub error: not connected", 0)
	}
	params := map[string]any{"name": req.Name, "args": req.Args, "session_id": session, "assistant": true}
	return n.send(ctx, c, req, session, params, false)
}

func (n CLI[H]) hasWorkerTarget(id string) bool {
	allowed, todo := n.reports.WorkerTarget(id)
	return allowed && todo != ""
}

func isVerifiedCLITool(name string) bool {
	return assistantwire.IsA2ATool(name) || name == assistantwire.ExpandEventTool || name == assistantwire.AgentCommunicationTool || name == "secret_store" || slices.Contains(nodekit.OnePasswordReadTools, name) || name == assistantwire.ArtifactToolName || strings.HasPrefix(name, "resource_")
}

// ReplayReport accepts only a worker session verified by the report outbox.
// Replay cannot assert desktop or assistant authority.
func (n CLI[H]) ReplayReport(ctx context.Context, req nodeclient.Request, session string) proto.ToolResult {
	return n.callSession(ctx, nil, req, session, false, false, false)
}

func (n CLI[H]) callSession(ctx context.Context, c net.Conn, req nodeclient.Request, session string, assistant, isAsstCaller, desktop bool) proto.ToolResult {
	if n.catalog.peer == nil {
		return proto.ErrorResult(proto.ToolErrorUnavailable, "Persona hub error: not connected", 0)
	}
	if !desktop {
		if err := n.sessionData.AwaitStateLoaded(ctx); err != nil {
			return Denied()
		}
	}
	isGuest, _, guestKind, guestTools, _ := n.agents.workers.guests.Resolve(session, n.peers.CallerDirectory(c, session))
	paneGuest := !desktop && !isAsstCaller && req.SessionID == "" && req.Pane != "" && session == n.agents.terminals.bindings.PaneSession(req.Pane)
	if isGuest && ((!desktop && !isAsstCaller && !paneGuest) || !assistantguest.ToolAllowed(guestKind, guestTools, req.Name)) {
		return Denied()
	}
	mcpSID := session
	if isGuest {
		mcpSID = n.catalog.guests.MCPSessionID(session)
	}
	params := assistantwire.LocalToolCallParams(req.Name, req.Args, mcpSID, assistant, isGuest)
	if !desktop {
		if assistantwire.IsResourceLaneTool(req.Name) {
			params["verified_lane_caller"] = true
		}
		if req.Name == assistantwire.ExpandEventTool {
			params["verified_event_caller"] = true
		}
	}
	return n.send(ctx, c, req, session, params, desktop)
}

func (n CLI[H]) send(ctx context.Context, c net.Conn, req nodeclient.Request, session string, params map[string]any, desktop bool) proto.ToolResult {
	if !desktop {
		if origin := n.catalog.sessions.Origin(session); origin != "" {
			params["origin"] = origin
		}
	}
	res, err := n.delivery.SendTool(ctx, c, req, session, params)
	if err != nil {
		return proto.ErrorResult(proto.ToolErrorUnavailable, "Persona hub error: "+err.Error(), 0)
	}
	return res
}
