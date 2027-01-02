package extmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/agentbrowser"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// DefaultBrowserBackend is the built-in ego lite backend name; CDPBrowserBackend is the built-in Linux loopback CDP backend name.
const (
	DefaultBrowserBackend = "ego"
	CDPBrowserBackend     = "cdp"
	maxBrowserTimeoutMs   = 120000
)

// siteGuardedBrowserBackend is implemented only by built-in backends whose nodes enforce permissions.browser.sites. Unexported so external/test backends cannot bypass the fail-closed site-guard check.
type siteGuardedBrowserBackend interface {
	enforcesBrowserSitePolicy() bool
}

var browserSlotRe = lazyre.New(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// browserSessionName maps (extID, slot) to an unambiguous browser task session name.
func browserSessionName(extID, slot string) string { return agentbrowser.SessionName(extID, slot) }

// BrowserBackend is a pluggable cross-machine browser automation driver exposed to extensions granted browser.run (#12866). The default implementation is ego lite (egoBrowserBackend); additional backends such as CDP or Playwright can implement this interface and register via Manager.RegisterBrowserBackend.
type BrowserBackend interface {
	Name() string
	Machines(ctx context.Context) ([]wire.BrowserMachine, error)
	Run(ctx context.Context, extID string, p wire.BrowserRunParams, policy BrowserSitePolicy) (wire.BrowserRunResult, error)
}

// BrowserSitePolicy is what an extension's browser.run may navigate to (extwire.BrowserSitePolicy, the contract a backend implements against).
type BrowserSitePolicy = extwire.BrowserSitePolicy

// RegisterBrowserBackend registers a pluggable BrowserBackend (e.g. a future CDP backend) on the manager.
func (h *Manager) RegisterBrowserBackend(b BrowserBackend) {
	h.browserBackends.Register(b)
}

func (h *Manager) ensureDefaultBrowserBackend() {
	h.browserBackends.RegisterIfAbsent(&egoBrowserBackend{h: h})
	h.browserBackends.RegisterIfAbsent(&cdpBrowserBackend{h: h})
}

// egoBrowserBackend drives Persona's built-in ego lite browser plugin across paired Macs.
type egoBrowserBackend struct{ h *Manager }

func (e *egoBrowserBackend) Name() string                    { return DefaultBrowserBackend }
func (e *egoBrowserBackend) enforcesBrowserSitePolicy() bool { return true }

func (e *egoBrowserBackend) Machines(context.Context) ([]wire.BrowserMachine, error) {
	out := []wire.BrowserMachine{}
	if e.h == nil {
		return out, nil
	}
	for _, m := range e.h.machinesNow() {
		b := e.h.browserOf(m)
		if b == nil || !b.Enabled || b.Backend == CDPBrowserBackend {
			continue
		}
		out = append(out, wire.BrowserMachine{
			MachineID: m.cfg.ID,
			Name:      m.name(),
			Backend:   DefaultBrowserBackend,
			Online:    m.isOnline(),
			Ready:     m.isOnline() && b.Ready,
		})
	}
	return out, nil
}

func (e *egoBrowserBackend) Run(ctx context.Context, extID string, p wire.BrowserRunParams, policy BrowserSitePolicy) (wire.BrowserRunResult, error) {
	return runBuiltinBrowserBackend(ctx, e.h, DefaultBrowserBackend, extID, p, policy)
}

// cdpBrowserBackend drives Persona's built-in Linux loopback Chromium CDP browser across paired Linux machines.
type cdpBrowserBackend struct{ h *Manager }

func (c *cdpBrowserBackend) Name() string                    { return CDPBrowserBackend }
func (c *cdpBrowserBackend) enforcesBrowserSitePolicy() bool { return true }

func (c *cdpBrowserBackend) Machines(context.Context) ([]wire.BrowserMachine, error) {
	out := []wire.BrowserMachine{}
	if c.h == nil {
		return out, nil
	}
	for _, m := range c.h.machinesNow() {
		b := c.h.browserOf(m)
		if b == nil || !b.Enabled || b.Backend != CDPBrowserBackend {
			continue
		}
		out = append(out, wire.BrowserMachine{
			MachineID: m.cfg.ID,
			Name:      m.name(),
			Backend:   CDPBrowserBackend,
			Online:    m.isOnline(),
			Ready:     m.isOnline() && b.Ready,
		})
	}
	return out, nil
}

func (c *cdpBrowserBackend) Run(ctx context.Context, extID string, p wire.BrowserRunParams, policy BrowserSitePolicy) (wire.BrowserRunResult, error) {
	return runBuiltinBrowserBackend(ctx, c.h, CDPBrowserBackend, extID, p, policy)
}

func runBuiltinBrowserBackend(ctx context.Context, h *Manager, backendName, extID string, p wire.BrowserRunParams, policy BrowserSitePolicy) (wire.BrowserRunResult, error) {
	m, err := h.browserMachine(p.MachineID)
	if err != nil {
		return wire.BrowserRunResult{}, &rpc.Error{Code: "browser_unavailable", Message: err.Error()}
	}
	b := h.browserOf(m)
	isCDP := b != nil && b.Backend == CDPBrowserBackend
	if backendName == CDPBrowserBackend && !isCDP {
		return wire.BrowserRunResult{}, &rpc.Error{Code: "browser_unavailable", Message: m.cfg.ID + " does not use the cdp browser backend"}
	}
	if backendName == DefaultBrowserBackend && isCDP {
		return wire.BrowserRunResult{}, &rpc.Error{Code: "browser_unavailable", Message: m.cfg.ID + " uses the cdp browser backend, not ego"}
	}
	if !isCDP {
		if why := h.browserDesktopRefusal(ctx, m); why != "" {
			return wire.BrowserRunResult{}, &rpc.Error{Code: "browser_unavailable", Message: why}
		}
	}
	if !policy.Legacy {
		m.mu.Lock()
		supported := slices.Contains(m.info.Capabilities, nodeproto.BrowserSiteAllowlist)
		m.mu.Unlock()
		if !supported {
			return wire.BrowserRunResult{}, &rpc.Error{Code: extension.CodeBrowserSiteGuardUnavailable,
				Message: "browser.run: the paired computer's node cannot enforce permissions.browser.sites; update that computer's node"}
		}
	}
	in := map[string]any{
		"session": browserSessionName(extID, p.Slot),
		"script":  p.Script,
	}
	if policy.Legacy {
		in["site_policy"] = "legacy"
	} else {
		in["site_policy"], in["allowed_sites"] = "allowlist", slices.Clone(policy.Sites)
	}
	if p.TimeoutMs > 0 {
		in["timeout_ms"] = p.TimeoutMs
	}
	if policy.ReadOnly {
		in["read_only"] = true
	}
	var res proto.ComputerResult
	if err := m.callBuiltin(ctx, "browser.call", in, &res); err != nil {
		var coded *rpc.Error
		if errors.As(err, &coded) && (coded.Code == extension.CodeBrowserSiteDenied || coded.Code == extension.CodeBrowserSiteGuardUnavailable) {
			return wire.BrowserRunResult{}, coded
		}
		return wire.BrowserRunResult{}, &rpc.Error{Code: "browser_failed", Message: err.Error()}
	}
	out := wire.BrowserRunResult{
		Backend: backendName,
		Output:  string(res.Output),
	}
	var parsed struct {
		Error string `json:"error"`
	}
	if len(res.Output) > 0 && json.Unmarshal(res.Output, &parsed) == nil && strings.TrimSpace(parsed.Error) != "" {
		out.Error = strings.TrimSpace(parsed.Error)
	}
	return out, nil
}

// extensionBrowserCall handles browser.machines and browser.run from extension id (#12866).
func (ps *extensions) extensionBrowserCall(ctx context.Context, id, method string, params json.RawMessage) (any, error) {
	if ps.reg == nil || !ps.reg.HubScopeAllowed(id, extension.ScopeBrowserRun) {
		data, _ := json.Marshal(map[string]string{"scope": extension.ScopeBrowserRun})
		return nil, &rpc.Error{Code: extension.CodePermissionDenied, Message: method + ": requires " + extension.ScopeBrowserRun, Data: data}
	}
	if ps.h == nil {
		return nil, &rpc.Error{Code: assistantwire.CodeAssistantOffline, Message: errAssistantOffline.Error()}
	}
	ps.h.ensureDefaultBrowserBackend()
	switch method {
	case "browser.machines":
		var p wire.BrowserMachinesParams
		if len(bytes.TrimSpace(params)) > 0 {
			dec := json.NewDecoder(bytes.NewReader(params))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&p); err != nil {
				return nil, &rpc.Error{Code: "invalid_params", Message: err.Error()}
			}
		}
		filter := strings.ToLower(strings.TrimSpace(p.Backend))
		var machines []wire.BrowserMachine
		for _, name := range ps.h.browserBackends.Names() {
			if filter != "" && name != filter {
				continue
			}
			b := ps.h.browserBackends.Get(name)
			if b == nil {
				continue
			}
			list, err := b.Machines(ctx)
			if err != nil {
				return nil, err
			}
			machines = append(machines, list...)
		}
		if machines == nil {
			machines = []wire.BrowserMachine{}
		}
		return wire.BrowserMachinesResult{Machines: machines}, nil
	case "browser.run":
		var p wire.BrowserRunParams
		if len(bytes.TrimSpace(params)) > 0 {
			dec := json.NewDecoder(bytes.NewReader(params))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&p); err != nil {
				return nil, &rpc.Error{Code: "invalid_params", Message: err.Error()}
			}
		}
		p.MachineID = strings.TrimSpace(p.MachineID)
		p.Slot = strings.TrimSpace(p.Slot)
		if p.MachineID == "" || !browserSlotRe.MatchString(p.Slot) || strings.TrimSpace(p.Script) == "" {
			return nil, &rpc.Error{Code: "invalid_params", Message: "machine_id, valid slot ([a-z0-9_-]{1,32}) and script are required"}
		}
		if p.TimeoutMs < 0 || p.TimeoutMs > maxBrowserTimeoutMs {
			return nil, &rpc.Error{Code: "invalid_params", Message: "timeout_ms must be between 0 and 120000"}
		}
		backendName := strings.ToLower(strings.TrimSpace(p.Backend))
		if backendName == "" {
			backendName = DefaultBrowserBackend
		}
		b := ps.h.browserBackends.Get(backendName)
		if b == nil {
			return nil, &rpc.Error{Code: "unknown_backend", Message: "unknown browser backend: " + backendName}
		}
		policy := BrowserSitePolicy{Legacy: true}
		if ext := ps.reg.Get(id); ext != nil && ext.Full != nil && ext.Full.Permissions.Browser != nil {
			policy = BrowserSitePolicy{Sites: slices.Clone(ext.Full.Permissions.Browser.Sites)}
		}
		if !policy.Legacy {
			guard, guarded := b.(siteGuardedBrowserBackend)
			if !guarded || !guard.enforcesBrowserSitePolicy() {
				return nil, &rpc.Error{
					Code:    extension.CodeBrowserSiteGuardUnavailable,
					Message: "browser.run: backend " + backendName + " cannot enforce permissions.browser.sites",
				}
			}
		}
		return b.Run(ctx, id, p, policy)
	default:
		return nil, &rpc.Error{Code: extension.CodeUnknownMethod, Message: "unknown method " + method}
	}
}
func (h *Manager) AgentBrowser(ctx context.Context, req agentbrowser.Request) proto.ToolResult {
	h.ensureDefaultBrowserBackend()
	return agentbrowser.Serve(ctx, req, h.agentBrowserBridge())
}
func (h *Manager) AgentBrowserRevoke(ctx context.Context, rev agentbrowser.Revocation) proto.ToolResult {
	h.ensureDefaultBrowserBackend()
	return agentbrowser.ServeRevocation(ctx, rev, h.agentBrowserBridge())
}
func (h *Manager) agentBrowserRevokeMachine(ctx context.Context, machineID string) {
	if rev, err := agentbrowser.NewRevocation(agentbrowser.RevokeReasonMachineDisabled, "", machineID, nil); err == nil {
		_ = h.AgentBrowserRevoke(ctx, rev)
	}
}
func (h *Manager) agentBrowserBridge() agentbrowser.Bridge {
	return agentbrowser.NewBridge(func() []agentbrowser.Backend {
		var out []agentbrowser.Backend
		for _, name := range h.browserBackends.Names() {
			b := h.browserBackends.Get(name)
			if b == nil {
				continue
			}
			g, ok := b.(siteGuardedBrowserBackend)
			out = append(out, agentbrowser.AdaptBackend(b.Name(), ok && g.enforcesBrowserSitePolicy(), b.Machines, b.Run))
		}
		return out
	}, func(machineID string) bool {
		m := h.machineByID(machineID)
		if m == nil {
			return false
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		return slices.Contains(m.info.Capabilities, nodeproto.BrowserSiteAllowlist)
	}, h.opts.Logf).WithTracker(agentbrowser.SharedTracker(h)).WithNodeHost(func(name string) (string, bool, bool) {
		m := h.machineByName(name)
		if m == nil {
			return "", false, false
		}
		return m.cfg.ID, m.isOnline(), true
	}, func(ctx context.Context, machineID, method string, params, out any) error {
		m := h.machineByID(machineID)
		if m == nil {
			return errors.New("machine unavailable")
		}
		return m.callBuiltin(ctx, method, params, out)
	}, func(ctx context.Context, machineID, method string, params, out any) error {
		m := h.machineByID(machineID)
		if m == nil {
			return errors.New("machine unavailable")
		}
		return m.call(ctx, method, params, out)
	}).WithPolicy(agentbrowser.SharedPolicyStore(h.cfg.dir), h.userLang, func(id string) (string, string, string) {
		m := h.machineByID(id)
		if m == nil {
			m = h.machineByName(id)
		}
		if m != nil {
			return m.cfg.ID, m.name(), m.browserOS()
		}
		return id, id, ""
	}).WithApproval(func(ctx context.Context, req agentbrowser.ApprovalRequest) (bool, string) {
		r, _ := h.approveCardWithClass(ctx, h.callerAsker(req.CallerMachine(), req.SessionID(), req.TargetMachine()), req.ToolName(), req.Summary(), req.Input(), req.DecisionClass(), false)
		if r.Allow != nil && *r.Allow {
			return true, ""
		}
		if res := notApprovedResolution(r); len(res.Content) > 0 {
			return false, res.Content[0].Text
		}
		return false, ""
	})
}

func (h *Manager) agentBrowserPolicyRoutes(api *http.ServeMux) {
	agentbrowser.RegisterPolicyRoutes(api, h.cfg.dir, h.logf, func(ctx context.Context, reason string) proto.ToolResult {
		rev, err := agentbrowser.NewGlobalRevocation(reason)
		if err != nil {
			return proto.TextResult(err.Error(), true)
		}
		return h.AgentBrowserRevoke(ctx, rev)
	}, func(ctx context.Context, id string) { h.agentBrowserRevokeMachine(ctx, id) })
}
