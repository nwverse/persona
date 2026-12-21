package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/node/launchhook"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type readonlyReportGrant struct {
	pane, session string
	ready         chan struct{}
}

// readonlyReportsPlatform reports whether a local read-only Codex start can
// hand reporting to the node through the sandbox-external persona_reports MCP
// server. Linux and macOS enforce Codex's kernel read-only sandbox; Windows
// keeps its restricted-socket reporting path.
func readonlyReportsPlatform(goos string) bool {
	return goos == "linux" || goos == "darwin"
}

// readonlyReportsReasonOn explains why a read-only Codex start gets no local
// reporting channel; "" means it gets one. An explicit --remote app-server,
// directly or through a managed launcher, runs its MCP servers off this
// machine. An external launch-exec hook receives the complete launch
// environment and may wrap the process, so a session-scoped reporting token is
// never attached while that hook is active.
func (n *Node) readonlyReportsReasonOn(goos, launcher string, argv []string, mode string) string {
	managed, _ := n.managedLauncher(launcher)
	switch {
	case !codexModeIsReadOnly(mode):
		return "not_read_only"
	case !readonlyReportsPlatform(goos):
		return "unsupported_platform"
	case n.bin == "":
		return "missing_node_binary"
	case codexOnRemote(argv):
		return "remote_app_server"
	case codexOnRemote(managed.Args):
		return "managed_remote_app_server"
	case launchhook.Configured(os.Environ()):
		return "launch_hook_active"
	default:
		return ""
	}
}

func (n *Node) localReadonlyReports(launcher string, argv []string, mode string) bool {
	return n.readonlyReportsReasonOn(runtime.GOOS, launcher, argv, mode) == ""
}

func readonlyReportArgs(binary string) []string {
	command, _ := json.Marshal(binary)
	enabledTools, _ := json.Marshal(assistantwire.ReadonlyReportToolNames)
	return []string{
		"-c", "mcp_servers.persona_reports.command=" + string(command),
		"-c", `mcp_servers.persona_reports.args=["mcp"]`,
		"-c", `mcp_servers.persona_reports.env={PERSONA_TOOL_SET="readonly_reports",PERSONA_ASSISTANT="0",PERSONA_SESSION_ID="",PERSONA_A2A_TOKEN="",PERSONA_MCP_EXCLUDE_A2A="0"}`,
		"-c", `mcp_servers.persona_reports.env_vars=["PERSONA_HOME","` + nodeclient.ReadonlyReportTokenEnv + `"]`,
		"-c", `mcp_servers.persona_reports.enabled_tools=` + string(enabledTools),
		"-c", `shell_environment_policy.set.` + nodeclient.ReadonlyReportTokenEnv + `=""`,
	}
}

// addReadonlyReportThreadConfig adds the same scoped reporting MCP server and
// shell token clearing to a prepared shared-daemon thread/start config. The
// session-lifetime, reusable token rides in the reporting server's own
// environment because the shared app-server does not share the pane's process
// environment; model shell commands still receive an empty token through
// shell_environment_policy.
func addReadonlyReportThreadConfig(params map[string]any, binary, home, token string) {
	if params == nil || token == "" {
		return
	}
	config, _ := params["config"].(map[string]any)
	if config == nil {
		config = map[string]any{}
		params["config"] = config
	}
	env := map[string]string{
		"PERSONA_TOOL_SET":                assistantwire.ReadonlyReportsToolSet,
		"PERSONA_ASSISTANT":               "0",
		"PERSONA_SESSION_ID":              "",
		"PERSONA_A2A_TOKEN":               "",
		"PERSONA_MCP_EXCLUDE_A2A":         "0",
		nodeclient.ReadonlyReportTokenEnv: token,
	}
	if home != "" {
		env["PERSONA_HOME"] = home
	}
	config["mcp_servers.persona_reports.command"] = binary
	config["mcp_servers.persona_reports.args"] = []string{"mcp"}
	config["mcp_servers.persona_reports.env"] = env
	config["mcp_servers.persona_reports.enabled_tools"] = slices.Clone(assistantwire.ReadonlyReportToolNames)
	config["shell_environment_policy.set."+nodeclient.ReadonlyReportTokenEnv] = ""
}

const (
	// readonlyReportTokenLen stays 64 hex characters. Its 8-character prefix is
	// the Node generation, letting a restarted generation reject an old token as
	// stale instead of silently treating it as an unknown credential.
	readonlyReportTokenLen     = 64
	readonlyReportEpochHexLen  = 8
	readonlyReportTokenEntropy = readonlyReportTokenLen - readonlyReportEpochHexLen
)

type readonlyReportPeerInfo struct {
	execPath string
	argv     []string
}

// inspectReadonlyReportPeer is a seam for tests that exercise the socket route
// without spawning a helper process. Production reads the kernel peer's
// executable and argument vector.
var inspectReadonlyReportPeer = func(pid int) (readonlyReportPeerInfo, error) {
	execPath, err := processExecPath(pid)
	if err != nil {
		return readonlyReportPeerInfo{}, err
	}
	argv, err := updateProcessArgv(pid)
	if err != nil {
		return readonlyReportPeerInfo{}, err
	}
	return readonlyReportPeerInfo{execPath: execPath, argv: argv}, nil
}

func (n *Node) ensureReadonlyEpochLocked() (string, error) {
	if n.readonlyEpoch == "" {
		epoch, err := randomHex(readonlyReportEpochHexLen / 2)
		if err != nil {
			return "", err
		}
		n.readonlyEpoch = epoch
	}
	return n.readonlyEpoch, nil
}

func sameNodeProgramFile(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	canonical := func(path string) string {
		if abs, err := filepath.Abs(path); err == nil {
			path = abs
		}
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			path = resolved
		}
		return filepath.Clean(path)
	}
	if canonical(a) == canonical(b) {
		return true
	}
	fa, err := os.Stat(a)
	if err != nil {
		return false
	}
	fb, err := os.Stat(b)
	if err != nil {
		return false
	}
	return os.SameFile(fa, fb)
}

// readonlyReportPeerTrusted accepts only the local `personad mcp` helper
// executable that Codex starts for persona_reports. The token is a
// session-lifetime reusable credential, so the Node additionally authenticates
// the caller process rather than trusting any same-user local socket client.
func (n *Node) readonlyReportPeerTrusted(pid int) bool {
	if pid <= 1 {
		return false
	}
	n.mu.Lock()
	bin := n.bin
	n.mu.Unlock()
	if bin == "" {
		return false
	}
	peer, err := inspectReadonlyReportPeer(pid)
	if err != nil {
		return false
	}
	if len(peer.argv) != 2 || peer.argv[1] != "mcp" {
		return false
	}
	// Both the kernel executable image and argv[0] must name this node binary;
	// argv[0] alone can be spoofed by an unrelated executable.
	return sameNodeProgramFile(peer.execPath, bin) && sameNodeProgramFile(peer.argv[0], bin)
}

func (n *Node) readonlyReportSessionLiveLocked(session, pane string) bool {
	if session == "" || pane == "" || n.panes[pane] != session {
		return false
	}
	if w := n.codexWaiting[pane]; w != nil && w.id == session {
		return true
	}
	if a, ok := n.agents[session]; ok {
		return a.PaneID == pane
	}
	// A freshly started Codex may not have its thread mapped into n.agents yet;
	// a live Codex agent in this pane is still proof that the bound session's
	// terminal exists. Explicit close/exit paths revoke the grant as well.
	if n.codexStarting[pane] {
		return true
	}
	for _, a := range n.agents {
		if a.PaneID == pane && a.Agent == "codex" {
			return true
		}
	}
	return false
}

func readonlyReportUnknownGrantMessage(token, epoch string) string {
	if epoch != "" && isHexToken(token) && !strings.HasPrefix(token, epoch) {
		return "Read-only report grant is stale after a node restart or connection change; resume the session to issue a new grant"
	}
	return "invalid read-only report grant"
}

func readonlyReportStaleGrantMessage() string {
	return "Read-only report grant has ended because its session or pane is no longer active"
}

func isHexToken(s string) bool {
	if len(s) != readonlyReportTokenLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

func (n *Node) issueReadonlyReports() (string, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	epoch, err := n.ensureReadonlyEpochLocked()
	if err != nil {
		return "", err
	}
	entropy, err := randomHex(readonlyReportTokenEntropy / 2)
	if err != nil {
		return "", err
	}
	token := epoch + entropy
	if n.readonlyReports == nil {
		n.readonlyReports = make(map[string]readonlyReportGrant)
	}
	for key, grant := range n.readonlyReports {
		if grant.pane != "" && grant.session != "" && !n.readonlyReportSessionLiveLocked(grant.session, grant.pane) {
			n.revokeReadonlyReportsLocked(key)
		}
	}
	n.readonlyReports[token] = readonlyReportGrant{ready: make(chan struct{})}
	return token, nil
}

func (n *Node) bindReadonlyReports(token, pane, session string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.bindReadonlyReportsLocked(token, pane, session)
}

func (n *Node) bindReadonlyReportsLocked(token, pane, session string) {
	if token == "" || pane == "" || session == "" {
		return
	}
	grant, exists := n.readonlyReports[token]
	if !exists || n.panes[pane] != session {
		return
	}
	for other, grant := range n.readonlyReports {
		if other != token && (grant.pane == pane || grant.session == session) {
			n.revokeReadonlyReportsLocked(other)
		}
	}
	grant.pane, grant.session = pane, session
	if grant.ready != nil && n.codexWaiting[pane] == nil {
		close(grant.ready)
		grant.ready = nil
	}
	n.readonlyReports[token] = grant
}

func (n *Node) revokeReadonlyReports(token string) {
	n.mu.Lock()
	n.revokeReadonlyReportsLocked(token)
	n.mu.Unlock()
}

func (n *Node) revokeReadonlyReportsLocked(token string) {
	if grant := n.readonlyReports[token]; grant.ready != nil {
		close(grant.ready)
	}
	delete(n.readonlyReports, token)
}

func (n *Node) revokePaneReportsLocked(pane string) {
	for token, grant := range n.readonlyReports {
		if grant.pane == pane {
			n.revokeReadonlyReportsLocked(token)
		}
	}
}

func (n *Node) revokeReadonlyReportsForSessionLocked(session string) {
	if session == "" {
		return
	}
	for token, grant := range n.readonlyReports {
		if grant.session == session {
			n.revokeReadonlyReportsLocked(token)
		}
	}
}

func (n *Node) revokeReadonlyReportsForSession(session string) {
	if session == "" {
		return
	}
	n.mu.Lock()
	n.revokeReadonlyReportsForSessionLocked(session)
	n.mu.Unlock()
}

func (n *Node) revokeAllReadonlyReports() {
	n.mu.Lock()
	count := len(n.readonlyReports)
	for token := range n.readonlyReports {
		n.revokeReadonlyReportsLocked(token)
	}
	n.readonlyReports = nil
	n.mu.Unlock()
	if count > 0 {
		n.logf("codex read-only reporting: revoked %d grant(s) on node shutdown", count)
	}
}

// revokeExitedReadonlyReportsLocked drops grants whose bound session left the
// committed host snapshot. n.panes intentionally keeps closed bindings for
// restore, so the live agent map is the authority for revocation. Callers hold
// n.mu after installing the new n.agents map.
func (n *Node) revokeExitedReadonlyReportsLocked() {
	for token, grant := range n.readonlyReports {
		if grant.pane == "" || grant.session == "" {
			continue
		}
		if n.panes[grant.pane] != grant.session {
			n.revokeReadonlyReportsLocked(token)
			continue
		}
		if w := n.codexWaiting[grant.pane]; w != nil && w.id == grant.session {
			continue
		}
		if live, ok := n.agents[grant.session]; ok && live.PaneID == grant.pane {
			continue
		}
		if n.codexStarting[grant.pane] {
			continue
		}
		// A Codex agent still listed in the pane may be an unnamed thread that
		// has not been mapped to its session id yet; keep its grant until the
		// pane itself disappears or changes owner.
		hasCodex := false
		for _, a := range n.agents {
			if a.PaneID == grant.pane && a.Agent == "codex" {
				hasCodex = true
				break
			}
		}
		if !hasCodex {
			n.revokeReadonlyReportsLocked(token)
		}
	}
}

func readonlyReportPeerRefusal(req sockRequest) any {
	msg := "Read-only reporting calls require the verified local personad mcp reporting helper"
	if req.Kind == "mcp.tools" {
		return assistantwire.MCPLocalToolsReply{MCPToolsReply: assistantwire.MCPToolsReply{Error: assistantwire.MCPDiscoveryFailure(msg)}}
	}
	return proto.ErrorResult(proto.ToolErrorDeclined, msg, 0)
}

// readonlyReportSocketRPC authenticates the local socket peer before applying
// the token grant. The token is a session-lifetime reusable credential, so the
// process boundary is enforced on every request rather than once at issue time.
func (n *Node) readonlyReportSocketRPC(ctx context.Context, req sockRequest, peerPID int) any {
	if !n.readonlyReportPeerTrusted(peerPID) {
		return readonlyReportPeerRefusal(req)
	}
	return n.readonlyReportRPC(ctx, req)
}

func (n *Node) readonlyReportRPC(ctx context.Context, req sockRequest) any {
	n.mu.Lock()
	grant, exists := n.readonlyReports[req.ReadonlyReportToken]
	if !exists {
		epoch, _ := n.ensureReadonlyEpochLocked()
		msg := readonlyReportUnknownGrantMessage(req.ReadonlyReportToken, epoch)
		n.mu.Unlock()
		if req.Kind == "mcp.tools" {
			return assistantwire.MCPLocalToolsReply{MCPToolsReply: assistantwire.MCPToolsReply{Error: assistantwire.MCPDiscoveryFailure(msg)}}
		}
		return proto.ErrorResult(proto.ToolErrorDeclined, msg, 0)
	}
	if grant.session != "" && !n.readonlyReportSessionLiveLocked(grant.session, grant.pane) {
		n.revokeReadonlyReportsLocked(req.ReadonlyReportToken)
		n.mu.Unlock()
		if req.Kind == "mcp.tools" {
			return assistantwire.MCPLocalToolsReply{MCPToolsReply: assistantwire.MCPToolsReply{Error: assistantwire.MCPDiscoveryFailure(readonlyReportStaleGrantMessage())}}
		}
		return proto.ErrorResult(proto.ToolErrorDeclined, readonlyReportStaleGrantMessage(), 0)
	}
	n.mu.Unlock()
	if req.Kind == "mcp.tools" {
		params := mcpToolsParams(req.Input, grant.session, false, req.Guest || n.guestOf(grant.session) != nil)
		res, err := n.discoverMCP(ctx, params)
		if err != nil {
			res.Error = assistantwire.MCPDiscoveryFailure(err.Error())
		}
		res.Tools = slices.DeleteFunc(res.Tools, func(tool proto.Tool) bool {
			return !assistantwire.IsReadonlyReportTool(compat.MCPToolIdentity(tool.Name))
		})
		res.ToolVisibility = nil
		return assistantwire.MCPLocalToolsReply{MCPToolsReply: res, Session: wireids.SessionID(grant.session), HideWorkSearch: true}
	}
	name := compat.MCPToolIdentity(req.Name)
	if req.Kind != "mcp.call" || !assistantwire.IsReadonlyReportTool(name) {
		return proto.ErrorResult(proto.ToolErrorDeclined, "Read-only report grant does not permit this request", 0)
	}
	if grant.ready != nil {
		select {
		case <-ctx.Done():
			return proto.ErrorResult(proto.ToolErrorDeclined, "Read-only report session is not ready", 0)
		case <-grant.ready:
		}
		n.mu.Lock()
		grant, exists = n.readonlyReports[req.ReadonlyReportToken]
		if !exists {
			epoch, _ := n.ensureReadonlyEpochLocked()
			msg := readonlyReportUnknownGrantMessage(req.ReadonlyReportToken, epoch)
			n.mu.Unlock()
			return proto.ErrorResult(proto.ToolErrorDeclined, msg, 0)
		}
		if !n.readonlyReportSessionLiveLocked(grant.session, grant.pane) {
			n.revokeReadonlyReportsLocked(req.ReadonlyReportToken)
			n.mu.Unlock()
			return proto.ErrorResult(proto.ToolErrorDeclined, readonlyReportStaleGrantMessage(), 0)
		}
		n.mu.Unlock()
	}
	if grant.session == "" || !n.readonlyReportSessionLive(grant.session, grant.pane) {
		n.mu.Lock()
		if current, ok := n.readonlyReports[req.ReadonlyReportToken]; ok && current.session == grant.session && !n.readonlyReportSessionLiveLocked(current.session, current.pane) {
			n.revokeReadonlyReportsLocked(req.ReadonlyReportToken)
		}
		n.mu.Unlock()
		return proto.ErrorResult(proto.ToolErrorDeclined, readonlyReportStaleGrantMessage(), 0)
	}
	if name == "report_to_supervisor" {
		if req.Guest {
			return reportRefused()
		}
		return n.acceptWorkerReport(ctx, grant.session, grant.pane, "", req.OpID, req.Args)
	}
	var res proto.ToolResult
	params := map[string]any{"name": name, "args": req.Args, "session_id": grant.session,
		"assistant": false, "guest": req.Guest || n.guestOf(grant.session) != nil}
	tvOwner := n.captureToolViewOwner(grant.session)
	if err := n.peer.Call(ctx, "mcp.call", params, &res); err != nil {
		return proto.TextResult("Persona hub error: "+err.Error(), true)
	}
	n.stripToolViewsForOwner(tvOwner, name, &res)
	return res
}

func (n *Node) readonlyReportSessionLive(session, pane string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.readonlyReportSessionLiveLocked(session, pane)
}
