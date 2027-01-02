package node

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"slices"
	"strings"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/ccplugin"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/larkgate/approval"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/secgate/readonlyreport"
	toolgate "github.com/nwverse/persona/server/internal/node/secgate/tools"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/startflow"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodecmd/localrpc"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolschema"
	"github.com/nwverse/persona/server/internal/wireids"
)

// hookPeerPID lets tests model SO_PEERCRED returning zero across sibling PID namespaces.
var hookPeerPID = peer.SocketPeerPID

func (n *Node) serveHookConn(ctx context.Context, c net.Conn, binding *socketBinding) {
	if readonlyreport.RestrictSocket(ctx, c, n.serveReadonlyTool) {
		c.Close()
		return
	}
	defer c.Close()
	r, line, req, ok := localrpc.Read(ctx, c, peer.IsHTTPRequestLine, ccplugin.Handler(n.servePlugin).ServeHTTP)
	if !ok {
		return
	}
	if req.ReadonlyReportToken != "" || req.ToolSet == assistantwire.ReadonlyReportsToolSet {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		go func() {
			_, _ = r.ReadByte()
			cancel()
		}()
		pid, pidErr := localrpc.PeerPID(c)
		if pidErr != nil || !localrpc.SameUser(c) {
			_ = json.NewEncoder(c).Encode(readonlyreport.FailureResult(req.Kind, readonlyreport.PeerRefusalMessage))
			return
		}
		_ = json.NewEncoder(c).Encode(n.reports().SocketRPC(ctx, req, pid, readonlyreport.NodePeer(processExecPath, updateProcessArgv), portSources{n}))
		return
	}
	if req.Kind == agyProfileDrainKind {
		drained := terminalOutputSocketPrivate(c, binding) && n.drainDisabledAgyProfile(req.Name)
		_ = json.NewEncoder(c).Encode(map[string]bool{"drained": drained})
		return
	}
	hookPID := localrpc.Identify(c, &req, hookPeerPID, translatePeerPID)
	if strings.HasPrefix(req.Kind, "net.") {
		n.serveNetSock(ctx, c, r, line)
		return
	}
	if req.Kind == "hook.display" {
		// A reply's lines as Claude shows them (livereply.go): Claude shows them only once the hook is done, so it is
		// answered before anything else is done with them.
		_, _ = c.Write([]byte(`{"ok":true}` + "\n"))
		n.displayHook(req.Input)
		return
	}
	sent := req // as it came: what the spool keeps of a hook event the connection could not send (hook_outbox.go)
	req.SessionID = n.processes.ResolveKey(req.SessionID)
	req.Pane = n.ownPane(req.Pane)
	// The caller going away (hook killed because the user answered in the terminal) cancels the request.
	ctx, cancel := context.WithCancel(hooks.WithCall(ctx, sent))
	defer cancel()
	go func() {
		_, _ = r.ReadByte()
		cancel()
	}()

	if req.Kind == termhost.OutputOpenKind {
		if !terminalOutputSocketPrivate(c, binding) {
			termhost.RefuseOutput(c)
			return
		}
		n.serveTerminalOutput(ctx, c, req.Input)
		return
	}

	if req.Kind == "hook" && n.replayed != nil {
		n.flow.Ahead().Note(req) // a deferred replay leaves newer live hooks alone
	}

	var resp any
	var postWrite func()
	var recoveryDelivered *compactRecoveryHookOutput
	var waitID string
	var wait *resident.MCPWait
	// Only a live socket can prove the caller and acknowledge a complete write.
	live := func(ctx context.Context, req sockRequest) (any, error) {
		owns := func(session string) bool {
			if hookPID <= 0 {
				return false
			}
			parent := hooks.ParentLookup(procStartMarkOf, localrpc.ErrNoPeer)
			if parent == nil {
				return false
			}
			id, ok := n.assistantCallers().AssistantOf(hookPID, parent)
			if !ok || id != session {
				return false
			}
			n.mu.Lock()
			defer n.mu.Unlock()
			p := n.processes.Session(id)
			return p.ProvesHooks()
		}
		return n.hookRequest(ctx, req, owns, &postWrite)
	}
	if result, handled := hooks.RouteHook(ctx, req, live, n.toolGate.Authorizer()); handled {
		if result.Output != nil {
			recoveryDelivered, _ = (*result.Output).(*compactRecoveryHookOutput)
		}
		resp = result
	} else if !n.bindRequest(ctx, c, &req) {
		resp = map[bool]any{true: map[string]any{"tools": []proto.Tool{}}, false: toolgate.Denied()}[req.Kind == "mcp.tools"]
	} else {
		switch req.Kind {
		case nodeclient.AgyHookKind: // an Antigravity CLI hook's report of the pane's conversation (agyhooks.go)
			resp = n.agyHookKind(req)
		case nodeclient.CodexBoundaryKind:
			resp = n.boundaryRequest(ctx, sent)
		case nodeclient.CursorHookKind: // a Cursor CLI hook's report of the pane's conversation and turn (cursor_pane.go)
			resp = n.cursorHookKind(req)
		case nodeclient.CodexHookKind:
			resp = map[string]any{"ok": n.hookDriver().Handle(req.Pane, req.Input)}
		case "claude-plugin.status": // which sessions' Persona plugin polls this node (ccplugin.go): installers, doctor
			resp = n.ccPluginStatusNow()
		case "ping": // personad node doctor, persona-link node switch: a round trip that changes nothing
			n.mu.Lock()
			machine := n.machineID
			n.mu.Unlock()
			pong := map[string]any{"ok": true, "program": n.Program, "version": n.Version, "pid": os.Getpid()}
			if n.bin != "" {
				pong["bin"] = n.bin
			}
			if machine != "" {
				pong["machine_id"] = machine
			}
			resp = pong
		case "update.inventory":
			var target nodeclient.UpdateInventoryTarget
			if err := json.Unmarshal(req.Input, &target); err != nil {
				resp = map[string]any{"error": "invalid explicit update inventory target"}
			} else if inventory, err := doctor.CollectUpdateInventory(ctx, inventoryOwners{n}, target, doctor.UpdateProcessCensus); err != nil {
				resp = map[string]any{"error": err.Error()}
			} else {
				resp = inventory
			}
		case "preflight": // personad node doctor's path-access check, read with this node's permissions (preflight.go)
			resp = n.preflightIn(ctx, i18n.Resolve(req.Locale).Or(i18n.Default))
		case "session_routes": // personad node doctor's multi-route session check (session_routes.go, #12604)
			resp = map[string]any{"sessions": n.routes().DoctorSessionRoutesList()}
		case "codex_hooks": // Read-only Codex observation hook health for the command-line doctor.
			if check, ok := doctor.CodexHooksCheck(ctx, i18n.Resolve(req.Locale).Or(i18n.Default), n.hookSource()); ok {
				resp = check
			} else {
				resp = map[string]any{}
			}
		case nodeclient.LarkCLIReadonlyKind:
			if terminalOutputSocketPrivate(c, binding) {
				resp = n.handleLarkCLIReadonlyCheck(ctx, c, req)
			} else {
				resp = nodeproto.CLIApproval{Reason: i18n.T(i18n.Resolve(req.Locale).Or(i18n.Default), "node-larkgate.runtime_denied")}
			}
		case "ask":
			resp = hooks.NewScripts(n.peer, n.flow.Outbox(), n).Ask(ctx, req, n.localOwner(ctx, c), n.ask)
		case "notify":
			resp = hooks.NewScripts(n.peer, n.flow.Outbox(), n).Notify(ctx, req, n.localOwner(ctx, c), n.flow.Spool(), n.replay)
		case "direction.create", "direction.progress", "conversation.quiet_send", "conversation.daemon_alert", nodeclient.DirectionFileKind, nodeclient.DirectionFilingKind:
			resp = hooks.Direction(ctx, n.peer, req, n.localOwner(ctx, c), n)
		case assistantwire.MethodDecisionRaise, assistantwire.MethodDecisionGet, assistantwire.MethodDecisionWithdraw:
			resp = hooks.NewScripts(n.peer, n.flow.Outbox(), n).Decision(ctx, req, n.localOwner(ctx, c))
		case assistantwire.MethodKBSearch, assistantwire.MethodKBList, assistantwire.MethodKBGet, nodeclient.KBPutDocKind: // personad kb read commands and put-doc
			if !n.localOwner(ctx, c) {
				resp = kbCLISockReply{OK: false, Code: "unavailable", Error: hooks.ScriptRefusal}
				break
			}
			resp = n.handleKBCLI(ctx, req)
		case "launcher.env": // personad launch <name>
			if n.guestOrUnloadedAssistantSockCaller(ctx, c) {
				p, ok := n.localGuestLauncherBootstrap(ctx, c, req.Name)
				if !ok {
					resp = map[string]any{"error": hooks.ScriptRefusal}
					break
				}
				if refused := n.launchKeyRefusal(req); refused != nil {
					resp = refused
					break
				}
				if !p.TakeGuestLaunch() {
					resp = map[string]any{"error": hooks.ScriptRefusal}
					break
				}
				resp = n.launcherEnv(req.Name)
				break
			}
			resp = n.launcherEnvFor(req)
		case readonlyreport.ReissueKind:
			resp = n.reissueReadonlyReportsFor(ctx, c, req)
		case "launcher.pi": // pi's Persona extension: the providers pi can use here (pi_providers.go)
			if n.guestOrUnloadedAssistantSockCaller(ctx, c) {
				resp = map[string]any{"error": hooks.ScriptRefusal}
				break
			}
			resp = n.piProvidersFor(ctx, req)
		case "secret.env": // personad launch --ticket (secretenv.go)
			if n.guestOrUnloadedAssistantSockCaller(ctx, c) {
				resp = map[string]any{"error": hooks.ScriptRefusal}
				break
			}
			resp = n.secretEnvFor(req)
		case "mcp.tools":
			if startflow.Reserved(req.SessionID) {
				resp = map[string]any{"tools": []proto.Tool{}}
				break
			}
			if req.A2AToken != "" || req.AgentBrowserToken != "" {
				if !n.localOwner(ctx, c) {
					resp = map[string]any{"tools": []proto.Tool{}}
					break
				}
				if req.AgentBrowserToken != "" {
					resp = n.scopedAgentBrowserMCP(ctx, req)
				} else {
					resp = n.scopedA2AMCP(ctx, req)
				}
				break
			}
			if err := n.awaitStateLoaded(ctx); err != nil {
				resp = map[string]any{"tools": []proto.Tool{}, "error": "session state loading"}
				break
			}
			if n.assistantCallers().ClosedRuntimeWorkerCaller(c) {
				resp = map[string]any{"tools": []proto.Tool{}}
				break
			}
			var peerLine []int
			if pid, err := localrpc.PeerPID(c); err == nil {
				peerLine = toolgate.Lineage(pid, parentPID)
			}
			deskConn, _, isDesktop := n.detectAgyDesktopLineage(peerLine)
			if req.MCPScope == nodeclient.MCPScopeDesktop && !isDesktop {
				resp = assistantwire.MCPLocalToolsReply{MCPToolsReply: assistantwire.MCPToolsReply{Tools: []proto.Tool{}}, HideWorkSearch: true}
				break
			}
			if req.MCPScope == nodeclient.MCPScopeAgyAgent && !n.authorizeAgyAgentMCP(ctx, c, peerLine, req, isDesktop) {
				resp = assistantwire.MCPLocalToolsReply{MCPToolsReply: assistantwire.MCPToolsReply{Tools: []proto.Tool{}}, HideWorkSearch: true}
				break
			}
			if isDesktop {
				if deskConn == nil {
					resp = assistantwire.MCPLocalToolsReply{MCPToolsReply: assistantwire.MCPToolsReply{Tools: []proto.Tool{}}, HideWorkSearch: true}
					break
				}
				session := ""
				if len(peerLine) > 0 {
					session = n.agentCallers().A2AAgentCaller(ctx, peerLine[0], parentPID, req, "")
				}
				callerCwd := n.mcpCallerCwd(c, session)
				params := localext.Query(req.Input, session, false, false)
				params.CallerCwd = callerCwd
				params.ToolSet = assistantwire.ToolSetDesktop
				res, err := n.catalog().Discover(ctx, params)
				if err != nil {
					resp = map[string]any{"tools": []proto.Tool{}, "error": err.Error()}
				} else {
					filterDesktopMCPTools(&res)
					res.ToolVisibility = nil
					resp = assistantwire.MCPLocalToolsReply{
						MCPToolsReply: res, Session: wireids.SessionID(session), HideWorkSearch: true,
					}
				}
				break
			}
			// The assistant's only when the node says so too (clicall.go mcpSession).
			session, assistant, rt := n.assistantCallers().MCPSession(c, req)
			if assistant {
				session = n.canonicalAssistantSession(session)
			}
			if rt != nil && assistant && (n.assistantCallers().RuntimeCallerImpersonates(c, rt, session) || (req.SessionID != "" && n.assistantCallers().RuntimeCallerImpersonates(c, rt, req.SessionID))) {
				resp = map[string]any{"tools": []proto.Tool{}}
				break
			}
			if session == "" && !assistant {
				line := toolgate.PeerLineage(c)
				var inT3 bool
				if len(line) > 0 {
					session, inT3 = n.agentCallers().T3CodeCodexCaller(line, parentPID, req)
				}
				if !inT3 {
					if req.CodexThreadID != "" {
						session = n.agentCallers().TaskCodexCaller(req.CodexThreadID)
					} else {
						session = n.PaneCaller(req.Pane) // an agent's: the hub tells a task leader's tools from any other's by it
					}
					if session == "" && len(line) > 0 {
						session = n.agentCallers().A2AAgentCaller(ctx, line[0], parentPID, req, "")
					}
				}
			}
			// A guest's (its MCP server says so, or this node knows it is one): the hub gives it only its own tools.
			callerCwd := n.mcpCallerCwd(c, session)
			detectedGuest, _, guestKind, guestTools, _ := n.guests(nil).Resolve(session, callerCwd)
			guest := req.Guest || detectedGuest
			if detectedGuest && (!assistant || sessionassistant.CheckGuestToolsForKind(guestKind, guestTools) != nil || (rt != nil && (!runtimeowner.SessionID(session) || !n.runtimeSupportsGuest(rt) || n.runtimes == nil || !n.runtimes.Owns(rt, session)))) {
				resp = map[string]any{"tools": []proto.Tool{}}
				break
			}
			if !detectedGuest && n.guestCaller(c) {
				resp = map[string]any{"tools": []proto.Tool{}}
				break
			}
			mcpSID := session
			if detectedGuest {
				mcpSID = n.guests(nil).MCPSessionID(session)
			}
			params := localext.Query(req.Input, mcpSID, assistant, guest)
			params.WithSOTASurface = req.WithSOTASurface
			params.WithSOTASurfaceScene = req.WithSOTASurfaceScene
			params.SOTAClient = req.SOTAClient
			params.CallerCwd = callerCwd
			// A supervision round's process asks for its narrower set (assistant_round.go); a manager that does not know
			// it gives the whole list.
			params.ToolSet = req.ToolSet
			res, err := n.catalog().Discover(ctx, params)
			if err != nil {
				resp = map[string]any{"tools": []proto.Tool{}, "error": err.Error()}
			} else {
				// A runtime's assistant conversation (Antigravity) lists its tools here, through `personad mcp`, not on the
				// runtime socket: the command gates' tools are its own, as there (runtimehost.go). Claude Code's assistant
				// runs those commands with Bash, through its hook. Only a full list: an unchanged one keeps what was sent.
				// shortcut: a gate that comes or goes while the hub's tools stay the same shows at their next change.
				visibility := localext.DiscoveryVisibility(res)
				visitor := n.sessionFlags().Visitor(session)
				nativeCodexGate := rt == nil && assistant && n.assistantOrigin(session) != originInbox && n.processes.NativeCodexGate(session, true) != nil
				if res.Tools != nil && (rt != nil || nativeCodexGate) && !guest && !visitor && req.ToolSet == "" && res.Error == "" {
					res.Tools = append(res.Tools, visibility.Filter(nodeassistant.GateTools(gateCatalogDeps{n}), compat.MCPToolIdentity)...)
				}
				if res.Tools != nil && detectedGuest {
					if sessionassistant.CheckGuestToolsForKind(guestKind, guestTools) != nil {
						res.Tools = []proto.Tool{}
					} else {
						res.Tools = slices.DeleteFunc(res.Tools, func(tool proto.Tool) bool {
							return !slices.Contains(guestTools, compat.MCPToolIdentity(tool.Name))
						})
					}
				}
				res.ToolVisibility = nil // decision metadata stays between the manager and node
				reply := assistantwire.MCPLocalToolsReply{
					MCPToolsReply: res, Session: wireids.SessionID(session), HideWorkSearch: !visibility.Allows(assistantwire.MCPWorkSearchTool), Space: assistant && !guest && !visitor && approval.Space(callerCwd) != approval.MainSpace,
				}
				if assistant && !guest && !visitor && req.ToolSet == "" {
					reply.OpeningList, _ = n.openingTools(session, rt, "")
				}
				resp = reply
			}
		case "mcp.opening_list":
			resp = n.offerOpeningTools(ctx, c, req)
		case nodeclient.ReportSubmit:
			resp = n.submitWorkerReport(ctx, c, req)
		case "cli.call": // personad tg: the node, not the caller, says whether it is the assistant (clicall.go)
			resp = n.toolCLI().Call(ctx, c, req)
		case "mcp.call":
			if startflow.Reserved(req.SessionID) {
				resp = proto.TextResult(startflow.ErrReserved.Error(), true)
				break
			}
			req.Name = compat.MCPToolIdentity(req.Name)
			if req.A2AToken != "" || req.AgentBrowserToken != "" {
				if req.CodeWriteHash != "" || !n.localOwner(ctx, c) {
					resp = proto.TextResult("A2A requires the runtime to own this session", true)
					break
				}
				if req.AgentBrowserToken != "" {
					resp = n.scopedAgentBrowserMCP(ctx, req)
				} else {
					resp = n.scopedA2AMCP(ctx, req)
				}
				break
			}
			if err := n.awaitStateLoaded(ctx); err != nil {
				resp = toolgate.Denied()
				break
			}
			if n.assistantCallers().ClosedRuntimeWorkerCaller(c) {
				resp = toolgate.Denied()
				break
			}
			var res proto.ToolResult
			var desktopAuth desktopCallAuth
			var peerLine []int
			if pid, err := localrpc.PeerPID(c); err == nil {
				peerLine = toolgate.Lineage(pid, parentPID)
				desktopAuth = n.authorizeDesktopCaller(ctx, peerLine, req, req.SessionID, "mcp")
			}
			if req.MCPScope == nodeclient.MCPScopeAgyAgent {
				if !n.authorizeAgyAgentMCP(ctx, c, peerLine, req, desktopAuth.isDesktop) {
					resp = proto.TextResult("Persona Agent tools are only available in Persona-started Antigravity CLI sessions.", true)
					break
				}
			} else if desktopAuth.isDesktop {
				if desktopAuth.sessionID == "" {
					resp = proto.TextResult(desktopAuth.refusalMsg, true)
					break
				}
			} else if req.MCPScope == nodeclient.MCPScopeDesktop {
				if req.Name == assistantwire.ArtifactToolName {
					resp = proto.TextResult(webPublishVerifiedSessionRequiredMsg(), true)
				} else {
					resp = proto.TextResult(desktopDisallowedToolMsg(req.Name), true)
				}
				break
			}
			var (
				session   string
				assistant bool
				rt        *runtimeowner.Conn
				sid       string
			)
			var readScopeSession string
			if desktopAuth.isDesktop {
				session = desktopAuth.sessionID
				sid = desktopAuth.sessionID
			} else {
				session, assistant, rt = n.assistantCallers().MCPSession(c, req)
				if assistant {
					session = n.canonicalAssistantSession(session)
				}
				sid = n.mcpCaller(req.Name, session, req.Pane, assistant)
				if session == "" && !assistant && req.CodexThreadID != "" && slices.Contains(callerTools, req.Name) {
					sid = n.agentCallers().TaskCodexCaller(req.CodexThreadID)
				}
				if !assistant && slices.Contains(callerTools, req.Name) {
					if line := toolgate.PeerLineage(c); len(line) > 0 {
						if t3, inT3 := n.agentCallers().T3CodeCodexCaller(line, parentPID, req); inT3 {
							sid = t3
						} else if sid == "" {
							if rtSID, inRuntime := n.agentCallers().RuntimeAgentCaller(line, req, session); inRuntime {
								sid = rtSID
							}
						}
					}
				}
				verifiedScope := assistantwire.IsResourceLaneTool(req.Name) || assistantwire.IsA2ATool(req.Name) || req.Name == assistantwire.ExpandEventTool || req.Name == assistantwire.AgentCommunicationTool || req.Name == assistantwire.WaitUntilTool || req.Name == "secret_store" || isOnePasswordReadTool(req.Name) || (!assistant && req.Name == assistantwire.ArtifactToolName)
				// A runtime's assistant conversation names its own session: a process of another conversation's worker does
				// not get to act as this one (todo_create filed under the wrong chat). Check req.SessionID as well because
				// mcpAssistantOf locks known runtime workers to their own attested session_id.
				if rt != nil && assistant && !verifiedScope && (n.assistantCallers().RuntimeCallerImpersonates(c, rt, sid) || (req.SessionID != "" && n.assistantCallers().RuntimeCallerImpersonates(c, rt, req.SessionID))) {
					impersonated := sid
					if req.SessionID != "" && n.assistantCallers().RuntimeCallerImpersonates(c, rt, req.SessionID) {
						impersonated = req.SessionID
					}
					n.logf("mcp.call %s: the caller is another assistant conversation's process than %s: refused", req.Name, short(impersonated))
					resp = proto.TextResult("this process belongs to another assistant conversation", true)
					break
				}
				if verifiedScope {
					// Pass the caller's explicit session claim (not the pane guess from mcpCaller)
					// so a live Claude process's sessions/<pid>.json wins over a stale pane binding.
					claimed := session
					if claimed == "" && !assistant && req.CodexThreadID != "" {
						claimed = sid
					}
					verifiedSID, verifiedAsst := n.agentCallers().A2ACaller(ctx, c, req, claimed)
					if req.Name == assistantwire.ArtifactToolName {
						// Never escalate an assistant=false call (such as an origin:inbox worker) to assistant=true;
						// keep assistant=false and lock sid to the verified canonical session.
						if verifiedAsst {
							sid = n.canonicalAssistantSession(verifiedSID)
						} else {
							sid = verifiedSID
						}
					} else {
						sid, assistant = verifiedSID, verifiedAsst
					}
					if sid == "" {
						resp = proto.TextResult(runtimeextras.VerifiedSessionRequiredMsg(req.Name), true)
						break
					}
				}
				if sid == "" && !assistant && !req.Guest && len(peerLine) > 0 {
					// Dynamic tool names are outside callerTools. Attest the worker for read scopes
					// without changing the session used by ordinary connector calls.
					readScopeSession = n.agentCallers().A2AAgentCaller(ctx, peerLine[0], parentPID, req, "")
				}
			}
			viewSession := sid
			if viewSession == "" && !assistant && req.Pane != "" {
				viewSession = n.PaneCaller(req.Pane)
			}
			detectedGuest, _, guestKind, guestTools, _ := n.guests(nil).Resolve(sid, n.mcpCallerCwd(c, sid))
			guest := req.Guest || detectedGuest
			paneGuestAgent := !assistant && req.SessionID == "" && req.Pane != "" && sid != "" &&
				sid == n.PaneCaller(req.Pane) && slices.Contains(callerTools, req.Name)
			if detectedGuest && ((!assistant && !paneGuestAgent) || !assistantguest.ToolAllowed(guestKind, guestTools, req.Name) || (rt != nil && (!runtimeowner.SessionID(sid) || !n.runtimeSupportsGuest(rt) || n.runtimes == nil || !n.runtimes.Owns(rt, sid)))) {
				resp = toolgate.Denied()
				break
			}
			if !detectedGuest && n.guestCaller(c) || req.CodeWriteHash != "" && (!req.CodeWriteSessionAllowed(sid, assistant, guest) || req.Name == toolMailSaveAttachment || nodeassistant.GateTool(gateCatalogDeps{n}, req.Name) != nil) {
				resp = toolgate.Denied()
				break
			}
			if req.Name == toolMailSaveAttachment { // writes on this machine (mailattachment.go)
				resp = n.saveMailAttachment(ctx, req.Args, sid, assistant, guest)
				break
			}
			// A command gate's tool runs here for a runtime's or native Codex's assistant conversation, as on the runtime
			// socket (runtimehost.go): through the gate (larkCheck), then the skill's script.
			runtimeGate := rt != nil && n.assistantCallers().RuntimeAssistantChat(rt, sid) && n.assistantCallers().RuntimeWorkerCaller(c, rt, sid)
			nativeCodexGate := rt == nil && assistant && n.assistantOrigin(sid) != originInbox && n.processes.NativeCodexGate(sid, false) != nil
			if !guest && !n.sessionFlags().Visitor(sid) && req.ToolSet == "" && (runtimeGate || nativeCodexGate) {
				if g := nodeassistant.GateTool(gateCatalogDeps{n}, req.Name); g != nil {
					if !n.catalog().Visible(ctx, sid, req.Name) {
						resp = toolgate.Denied()
						break
					}
					resp = nodeassistant.AssistantGateTool(ctx, gateExecDeps{gateCatalogDeps{n}}, g, sid, req.Args)
					break
				}
			}
			mcpSID := sid
			if detectedGuest {
				mcpSID = n.guests(nil).MCPSessionID(sid)
			}
			params := req.MCPCallParams(mcpSID, assistant, guest, runtimereg.MCPOpID(req.OpID))
			assistantwire.MarkVerifiedSecretStoreCaller(params, req.Name, assistant, guest, desktopAuth.isDesktop)
			if !desktopAuth.isDesktop && assistantwire.IsResourceLaneTool(req.Name) {
				params["verified_lane_caller"] = true
			}
			if req.Name == assistantwire.ExpandEventTool {
				params["verified_event_caller"] = true
			}
			if sid == "" && viewSession != "" {
				params["visibility_session_id"] = viewSession
			}
			n.putMCPCallerCwd(c, params, sid)
			if readScopeSession != "" && !guest {
				params["read_scope_session_id"] = readScopeSession
				n.putMCPCallerCwd(c, params, readScopeSession)
			}
			// Only attach live source_permission when the caller is not making a mismatched session claim.
			if assistant || req.SessionID == "" || n.canonicalAssistantSession(req.SessionID) == sid {
				n.putSourcePermission(c, params, sid, req.Name, req.Args)
			}
			if origin := n.assistantOrigin(sid); origin != "" {
				params["origin"] = origin
			}
			n.sessionFlags().RouterMCPAttestation(sid).ApplyCallParams(params, !guest && sid != "")
			if req.WaitUpdates {
				waitID, wait = n.mcpWaits.Begin(c)
				if wait != nil {
					params["wait_updates"], params["call_id"] = true, waitID
				}
			}
			tvOwner := n.captureToolViewOwner(viewSession)
			if err := n.resident.HandoverHold().CallAfterConnHold(ctx, &n.mgrEpoch, func() error { return n.peer.Call(ctx, "mcp.call", params, &res) }); err != nil {
				res = proto.TextResult("Persona hub error: "+err.Error(), true)
			}
			if res.IsError && res.ErrorKind == toolschema.Outdated {
				n.toolGate.Evict(mcpSID)
			}
			n.stripToolViewsForOwner(tvOwner, req.Name, &res)
			resp = res
		default:
			if strings.HasPrefix(req.Kind, "bundle_update.") && (n.guestOrUnloadedAssistantSockCaller(ctx, c)) {
				resp = map[string]any{"ok": false, "error": hooks.ScriptRefusal}
				break
			}
			if bundleResp, bundlePostWrite, handled := n.reload.bundleUpdate().HandleSock(ctx, req.Kind, req.Input); handled {
				resp = bundleResp
				postWrite = bundlePostWrite
			} else {
				resp = map[string]any{"error": "unknown kind"}
			}
		}
	}
	if wait != nil {
		n.mcpWaits.Finish(waitID, wait, resp)
		return
	}
	b, _ := json.Marshal(resp)
	if written, err := c.Write(append(b, '\n')); err == nil && written == len(b)+1 {
		if recoveryDelivered != nil {
			n.state.HookRecoveryDelivered(recoveryDelivered.session, recoveryDelivered.checkpoint)
		}
		if postWrite != nil {
			postWrite()
		}
	}
}

func (n *Node) localOwner(ctx context.Context, c net.Conn) bool {
	if n.awaitStateLoaded(ctx) != nil || n.guestCaller(c) || n.assistantCallers().ClosedRuntimeWorkerCaller(c) {
		return false
	}
	visitor, unsure := n.requestOf(c, 0)
	return visitor == "" && len(unsure) == 0
}

// ScriptPane resolves the bound session and its transcript title at the time of the request.
func (n *Node) ScriptPane(pane string) (id, title string) {
	if pane != "" {
		id = n.panes.View().Session(pane)
	}
	if id != "" {
		if path := n.TranscriptPath(id); path != "" {
			if st, err := os.Stat(path); err == nil {
				title = n.metadata().Read(path, st).Tail().Title
			}
		}
	}
	return id, title
}

// NoticeTarget uses the session's own directory for the notification check.
func (n *Node) NoticeTarget(pane string) (string, bool) {
	if pane == "" {
		return "", false
	}
	id := n.panes.View().Session(pane)
	return id, id != "" && n.Blocked(id, n.sessionCwd(id))
}
