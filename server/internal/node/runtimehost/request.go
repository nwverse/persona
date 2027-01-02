package runtimehost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexclaims"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/node/localext/agentbrowsermcp"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/runtimepkg"
)

// Protocol is the runtime wire's version, answered to runtime.hello; it grows only for changes old runtimes misread.
const Protocol = 1

// Request answers a runtime's call.
func (rh *Host) Request(ctx context.Context, h *runtimeowner.Conn, method string, params json.RawMessage) (any, error) {
	if method != runtimeextras.MethodRuntimeHello && method != "runtime.package" && h.IsUpdateOnly() {
		return nil, &rpc.Error{Code: "runtime_conflict", Message: "outdated external agy companion; update-only connection"}
	}
	switch method {
	case runtimeextras.MethodRuntimeHello:
		var hello runtimewire.Hello
		if err := json.Unmarshal(params, &hello); err != nil {
			return nil, fmt.Errorf("bad runtime.hello: %w", err)
		}
		hello.Runtime = strings.TrimSpace(hello.Runtime)
		if hello.Runtime == "" || !runtimeowner.ValidID(hello.Runtime) {
			return nil, errors.New("runtime.hello needs a runtime id ([A-Za-z0-9][A-Za-z0-9_.-]*)")
		}
		hello.Name = strings.TrimSpace(hello.Name)
		if hello.Agent = strings.TrimSpace(hello.Agent); hello.Agent != "" && !runtimeowner.ValidID(hello.Agent) {
			return nil, fmt.Errorf("runtime.hello: bad agent %q", hello.Agent)
		}
		hello.Instance = strings.TrimSpace(hello.Instance)
		hello.Launchers = CleanLaunchers(hello.Launchers)
		h.HoldNotices()
		updateOnly, err := rh.registerRuntime(ctx, h, hello)
		if err != nil {
			rh.releaseHubAfterHello(h)
			runtimeextras.LogRuntime(rh.logger.Printf, "refused", hello.Runtime, h.Serial(), "", err)
			return nil, err
		}
		// Features this node speaks beyond the first protocol; each maps to its handler file:
		// prefer_running/resume_argv (resident/runtimeowner, pi.go), handover, transcript (runtimetranscript.go),
		// codex_thread (runtimecodex.go), agy_conversation (runtimeagy.go, socket only), unlisted_transcripts,
		// launchers/start_params/modes, resume (runtimecontrol.go), workspaces (runtimeworkspaces.go), runtime_pools (socket only), codex_claims.
		features := []string{"prefer_running", "resume_argv", "handover", "transcript", "launchers", "start_params", "modes", "resume", "codex_thread", "unlisted_transcripts", "workspaces", "usage", "session_live"}
		var agyReadonlySandbox []string
		enforceReadonlySent := false
		if !h.IsDaemon() {
			features = append(features, append([]string{"usage_windows", "leader_tools", "supervision_policy", "a2a_mcp", "agent_browser_mcp", "remote_agent", "memory_tools", "codex_claims", "input", "runtime_pools", "keep_sessions", "agy_conversation", nodekit.VisitorRunFeature}, rh.remoteBridge.DriverSPIFeatures()...)...)
			if cur := rh.current(); !updateOnly && cur != nil && h.SupportsEnforcedReadonlyMode(false) {
				if sandbox, offered := cur.proofs.ReadonlyOffer(h); offered {
					features, agyReadonlySandbox, enforceReadonlySent = append(features, "enforce_readonly"), sandbox, true
				}
			}
			if hello.Caps.Assistant {
				features = append(features, "assistant_pids")
				if hello.Caps.AssistantEnvironment && !hello.Caps.RemoteAgent {
					features = append(features, "assistant_command_gate", "assistant_write_boundary")
				}
				if !updateOnly && h.InboxPolicy() {
					features = append(features, "inbox_policy")
				}
			}
		}
		offer := rh.packageOffer(h, hello)
		h.Offered(enforceReadonlySent, len(agyReadonlySandbox) > 0)
		if updateOnly {
			rh.releaseHubAfterHello(h)
			res := map[string]any{"protocol": Protocol, "node_version": rh.version, "hub": false, "features": features}
			if offer != nil {
				res["update"] = offer
			}
			return res, nil
		}
		rh.attachRuntimeDriver(h, hello)
		runtimeextras.LogRuntime(rh.logger.Printf, "connected", hello.Runtime, h.Serial(), hello.Version, nil)
		rh.claimCodex(h, runtimewireCodexClaims(hello.CodexClaims))
		if cursor.LendsAssistantCap(hello.Runtime) || (rh.autoCompanions || hello.Driver != nil) && (hello.Launcher != "" || len(hello.Launchers) > 0) {
			if n := rh.current(); n != nil && n.peer != nil {
				_ = n.peer.Notify("launchers.changed", map[string]any{})
			}
		}
		said := rh.notices()
		h.ToldInReply(said)
		onQuarantine := rh.companions.QuarantineWake(h)
		h.Offered(enforceReadonlySent, len(agyReadonlySandbox) > 0)
		afterHello := func() {
			rh.releaseHubAfterHello(h)
			if !h.IsDaemon() {
				runner := runtimeextras.NewRuntimeProbeRunner(hello.Runtime, h.Serial(), h.Peer(), runtimeextras.LivenessConfigFromEnv(), rh.logger.Printf, onQuarantine)
				h.StartLiveness(context.Background(), runner)
			}
		}
		if !rpc.AfterReply(ctx, afterHello) {
			afterHello()
		}
		res := map[string]any{"protocol": Protocol, "node_version": rh.version, "hub": said.Connected, "features": features}
		if len(agyReadonlySandbox) > 0 {
			res["readonly_sandbox"] = agyReadonlySandbox
		}
		if !h.IsDaemon() && len(said.Keep) > 0 {
			res["keep_sessions"] = said.Keep
		}
		if offer != nil {
			res["update"] = offer
		}
		return res, nil
	case "runtime.package":
		return rh.servePackage(h, params)
	case "runtime.a2a_mcp":
		return rh.a2aMCPToken(h, params)
	case "runtime.agent_browser_mcp":
		return rh.agentBrowserMCPToken(h, params)
	case "runtime.visitor_run":
		if n := rh.current(); n != nil {
			bin, visitor, err := n.calls.VisitorCheck(ctx)
			return nodekit.VisitorRun(params, bin, err, visitor)
		}
		return nil, &rpc.Error{Message: "no hub connected", Code: "node_gone"}
	case "session.attest_origin", "session.attest_guest":
		n := rh.current()
		if n == nil {
			return nil, &rpc.Error{Message: "no hub connected", Code: "node_gone"}
		}
		attest := n.proofs.AttestGuest
		if method == "session.attest_origin" {
			attest = n.proofs.AttestOrigin
		}
		if err := attest(rh.reg, h, params); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil
	case "interaction.create":
		n := rh.current()
		if n == nil { // no hub to put it in front of the phone: ask again (same id) once one is connected
			return nil, &rpc.Error{Message: "no hub connected", Code: "node_gone"}
		}
		return n.calls.Ask(ctx, h, params)
	case "mcp.tools":
		n := rh.current()
		if n == nil || n.peer == nil {
			return map[string]any{"tools": []proto.Tool{}}, nil
		}
		tools, err := n.calls.Tools(ctx, rh.reg, h, params)
		if err != nil {
			return nil, err
		}
		return map[string]any{"tools": tools}, nil
	case "mcp.call":
		var p runtimewire.ToolCall
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, fmt.Errorf("bad mcp.call: %w", err)
		}
		// A hub that went away moments ago is switching (a planned restart or a slot switch): the call waits for the
		// next one instead of failing at once (awaitHub). Nothing was sent yet, so it cannot run twice.
		n := rh.awaitHub(ctx)
		if n == nil || n.peer == nil {
			return proto.TextResult("Persona hub is not connected", true), nil
		}
		return n.calls.Call(ctx, rh.reg, h, p)
	}
	return nil, fmt.Errorf("unknown method %s", method)
}

// packageOffer is the update a runtime gets in its hello reply (docs/integrations/runtimes.md "Auto-update"): this node's package of
// the name the runtime runs, when the hashes differ. A daemon gets none: its code is not this machine's to replace
// (its link does not pass the package on either).
func (rh *Host) packageOffer(h *runtimeowner.Conn, hello runtimewire.Hello) map[string]any {
	if hello.Package == nil || h.IsDaemon() || !runtimepkg.NameRe.MatchString(hello.Package.Name) {
		return nil
	}
	pkg, err := runtimepkg.Load(hello.Package.Name)
	if err != nil {
		rh.logger.Printf("runtime %s: package %s: %v", hello.Runtime, hello.Package.Name, err)
		return nil
	}
	if pkg == nil || pkg.Hash == hello.Package.Hash {
		return nil
	}
	rh.logger.Printf("runtime %s #%d: offering package %s %s (it runs %s)", hello.Runtime, h.Serial(), pkg.Name, runtimeextras.PkgHash(pkg.Hash), runtimeextras.PkgHash(hello.Package.Hash))
	return map[string]any{"name": pkg.Name, "hash": pkg.Hash, "version": rh.version}
}

// servePackage answers runtime.package {name}: the files of this node's package, base64, with their hash.
func (rh *Host) servePackage(h *runtimeowner.Conn, params json.RawMessage) (any, error) {
	if h.IsDaemon() {
		return nil, UnsupportedForDaemons("runtime packages")
	}
	id, updatePkg, updateRuntime := h.PackageAccess()
	if id == "" && updatePkg == "" {
		return nil, errors.New("runtime.package before runtime.hello")
	}
	var p struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(params, &p)
	if !runtimepkg.NameRe.MatchString(p.Name) {
		return nil, &rpc.Error{Message: fmt.Sprintf("bad package name %q", p.Name), Code: "bad_request"}
	}
	if id == "" && compat.RuntimePackage(p.Name) != compat.RuntimePackage(updatePkg) {
		return nil, &rpc.Error{Message: fmt.Sprintf("package %q is not offered for this update-only connection", p.Name), Code: "bad_request"}
	}
	pkg, err := runtimepkg.Load(p.Name)
	if err != nil {
		return nil, err
	}
	if pkg == nil {
		return nil, &rpc.Error{Message: "this personad carries no package " + p.Name, Code: "not_found"}
	}
	files := runtimeextras.EncodePackageFiles(pkg.Files)
	logID := id
	if logID == "" {
		logID = updateRuntime
	}
	rh.logger.Printf("runtime %s #%d: sent package %s %s", logID, h.Serial(), pkg.Name, runtimeextras.PkgHash(pkg.Hash))
	return map[string]any{"name": pkg.Name, "hash": pkg.Hash, "version": rh.version, "files": files}, nil
}

// A local runtime can give its provider process a narrowly scoped MCP ticket.
// Providers discover tools during startup. Calls require a session owned by
// the runtime that issued the ticket.
func (rh *Host) a2aMCPToken(h *runtimeowner.Conn, params json.RawMessage) (any, error) {
	n := rh.current()
	return agentbrowsermcp.MintA2AToken(params, h.ID(), h.IsDaemon(), n != nil, func(id string) error { return n.proofs.AuthorizeToken(h, id) })
}

// agentBrowserMCPToken mints the separate, default-off read-only browser ticket scope.
func (rh *Host) agentBrowserMCPToken(h *runtimeowner.Conn, params json.RawMessage) (any, error) {
	n := rh.current()
	if n == nil {
		return nil, errors.New("agent browser MCP is temporarily unavailable")
	}
	dir := n.dir
	return agentbrowsermcp.GateFor(dir).MintBrowserTicket(h.ID(), h.IsDaemon(), params, func(id string) error { return n.proofs.AuthorizeToken(h, id) })
}

// claimCodex records what h's runtime claims with the hello it just said (none: it claims nothing from now on), and has
// the Node serving the hub leave the instances it claims before the hello is answered. A daemon claims nothing.
func runtimewireCodexClaims(claims []runtimewire.CodexClaim) []codexclaims.Claim {
	if len(claims) == 0 {
		return nil
	}
	out := make([]codexclaims.Claim, len(claims))
	for i, c := range claims {
		out[i] = codexclaims.Claim{Home: c.Home, Endpoint: c.Endpoint}
	}
	return out
}

func (rh *Host) claimCodex(h *runtimeowner.Conn, claims []codexclaims.Claim) {
	if h.IsDaemon() {
		claims = nil
	}
	claims = codexclaims.Clean(claims)
	if !rh.reg.SetCodexClaims(h, claims) || len(claims) == 0 {
		return
	}
	rh.logger.Printf("runtime %s #%d claims %d Codex app-server instance(s) it serves", h.ID(), h.Serial(), len(claims))
	if n := rh.current(); n != nil {
		n.local.ReleaseClaimedCodex()
	}
}
