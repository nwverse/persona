// Package agentbrowser holds the read-only standalone coding Agent browser bridge policy gate,
// the guarded backend contract it executes through, and the shared browser session namespace and
// backend registry helpers. It is pure apart from the injected Bridge callbacks.
//
//persona:layer library
package agentbrowser

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/browsersite"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/permissionmodel"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// AgentRunPrefix marks a BrowserBackend.Run extension id as an agent browser call for the
	// "agent-<hash>-<slot>" session namespace. Extension ids cannot contain ':'.
	AgentRunPrefix = "agent:"
)

var (
	slotRe = lazyre.New(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	idRe   = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
)

// Named is the minimal registry key contract.
type Named interface{ Name() string }

// Registry is the pluggable browser backend registry shared with the extension manager.
type Registry[T Named] struct {
	mu       sync.RWMutex
	backends map[string]T
}

// Register adds b under its lower-case trimmed Name.
func (r *Registry[T]) Register(b T) {
	if any(b) == nil {
		return
	}
	if strings.TrimSpace(b.Name()) == "" {
		return
	}
	r.mu.Lock()
	if r.backends == nil {
		r.backends = map[string]T{}
	}
	r.backends[strings.ToLower(strings.TrimSpace(b.Name()))] = b
	r.mu.Unlock()
}

// RegisterIfAbsent adds b only when its name is not registered yet.
func (r *Registry[T]) RegisterIfAbsent(b T) {
	if any(b) == nil {
		return
	}
	key := strings.ToLower(strings.TrimSpace(b.Name()))
	if key == "" {
		return
	}
	r.mu.Lock()
	if r.backends == nil {
		r.backends = map[string]T{}
	}
	if _, exists := r.backends[key]; !exists {
		r.backends[key] = b
	}
	r.mu.Unlock()
}

// Get returns the backend stored under name, case-insensitively.
func (r *Registry[T]) Get(name string) T {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.backends[strings.ToLower(strings.TrimSpace(name))]
}

// Names returns the registered backend names in sorted order.
func (r *Registry[T]) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.backends))
	for k := range r.backends {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// AgentSessionName is the isolated browser task-space name for one standalone Agent session.
func AgentSessionName(sessionID, slot string) string {
	sum := sha256.Sum256([]byte(sessionID))
	return "agent-" + hex.EncodeToString(sum[:12]) + "-" + slot
}

// SessionName maps an extension id or an agent run id to its browser task-space name.
func SessionName(extID, slot string) string {
	if id, ok := strings.CutPrefix(extID, AgentRunPrefix); ok {
		return AgentSessionName(id, slot)
	}
	sum := sha256.Sum256([]byte(extID))
	return "ext-" + hex.EncodeToString(sum[:12]) + "-" + slot
}

// Backend is one guarded browser backend adapter handed to the policy gate.
type Backend interface {
	Name() string
	Guarded() bool
	Machines(ctx context.Context) ([]wire.BrowserMachine, error)
	Run(ctx context.Context, extID, machineID, slot, script string, policy extwire.BrowserSitePolicy) (wire.BrowserRunResult, error)
}

// Bridge supplies the extension manager's guarded backends, node capability lookup and log sink.
type Bridge struct {
	backends func() []Backend
	capable  func(machineID string) bool
	logf     func(format string, args ...any)
}

// NewBridge builds the guarded backend bridge used by the extension manager.
func NewBridge(backends func() []Backend, capable func(machineID string) bool, logf func(format string, args ...any)) Bridge {
	return Bridge{backends: backends, capable: capable, logf: logf}
}

// Request is one evaluated standalone coding Agent browser call. Policy, Trigger and
// InheritedCeiling are resolved by the Hub from live owner and session state, never from the Agent.
type Request struct {
	action        string
	callerMachine string
	sessionID     string
	runtimeID     string
	targetMachine string
	slot          string
	full          bool
	allowedSites  []string
	policy        permissionmodel.Policy
	trigger       permissionmodel.TriggerContext
	inherited     permissionmodel.Outcome
	guest         bool
}

// NewRequest starts a request from the caller identity and authoritative policy context.
func NewRequest(action, callerMachine, sessionID, runtimeID string, policy permissionmodel.Policy, trigger permissionmodel.TriggerContext) Request {
	return Request{action: action, callerMachine: callerMachine, sessionID: sessionID, runtimeID: runtimeID, policy: policy, trigger: trigger}
}

func (r Request) WithTargetMachine(machine string) Request { r.targetMachine = machine; return r }
func (r Request) WithSlot(slot string) Request             { r.slot = slot; return r }
func (r Request) WithFull(full bool) Request               { r.full = full; return r }
func (r Request) WithAllowedSites(sites []string) Request {
	r.allowedSites = slices.Clone(sites)
	return r
}
func (r Request) WithInheritedCeiling(o permissionmodel.Outcome) Request { r.inherited = o; return r }
func (r Request) WithGuest(guest bool) Request                           { r.guest = guest; return r }

// Read accessors for the immutable request fields.
func (r Request) Action() string                            { return r.action }
func (r Request) CallerMachine() string                     { return r.callerMachine }
func (r Request) SessionID() string                         { return r.sessionID }
func (r Request) RuntimeID() string                         { return r.runtimeID }
func (r Request) TargetMachine() string                     { return r.targetMachine }
func (r Request) Slot() string                              { return r.slot }
func (r Request) Full() bool                                { return r.full }
func (r Request) AllowedSites() []string                    { return slices.Clone(r.allowedSites) }
func (r Request) Policy() permissionmodel.Policy            { return r.policy }
func (r Request) Trigger() permissionmodel.TriggerContext   { return r.trigger }
func (r Request) InheritedCeiling() permissionmodel.Outcome { return r.inherited }
func (r Request) Guest() bool                               { return r.guest }

// auditRecord is the structured audit line emitted for every evaluated call. It never carries
// scripts, page content, snapshots, cookies, secrets or raw tool output.
type auditRecord struct {
	action           string
	callerMachine    string
	sessionID        string
	runtimeID        string
	targetMachine    string
	backend          string
	slot             string
	triggerSource    string
	provenance       string
	strictestTrack   string
	triggerCeiling   string
	outcome          string
	reasonCode       string
	effectiveCeiling string
	matchedRuleID    string
	requiresAudit    bool
	stepUpRequired   bool
	durationMS       int64
}

func (a auditRecord) MarshalJSON() ([]byte, error) {
	m := map[string]any{"action": a.action, "duration_ms": a.durationMS}
	if a.callerMachine != "" {
		m["caller_machine"] = a.callerMachine
	}
	if a.sessionID != "" {
		m["session_id"] = a.sessionID
	}
	if a.runtimeID != "" {
		m["runtime_id"] = a.runtimeID
	}
	if a.targetMachine != "" {
		m["target_machine"] = a.targetMachine
	}
	if a.backend != "" {
		m["backend"] = a.backend
	}
	if a.slot != "" {
		m["slot"] = a.slot
	}
	if a.triggerSource != "" {
		m["trigger_source"] = a.triggerSource
	}
	if a.provenance != "" {
		m["provenance"] = a.provenance
	}
	if a.strictestTrack != "" {
		m["strictest_track"] = a.strictestTrack
	}
	if a.triggerCeiling != "" {
		m["trigger_ceiling"] = a.triggerCeiling
	}
	if a.outcome != "" {
		m["outcome"] = a.outcome
	}
	if a.reasonCode != "" {
		m["reason_code"] = a.reasonCode
	}
	if a.effectiveCeiling != "" {
		m["effective_ceiling"] = a.effectiveCeiling
	}
	if a.matchedRuleID != "" {
		m["matched_rule_id"] = a.matchedRuleID
	}
	if a.requiresAudit {
		m["requires_audit"] = true
	}
	if a.stepUpRequired {
		m["step_up_required"] = true
	}
	return json.Marshal(m)
}

// SitePolicy canonicalizes an owner site allowlist into an exact-HTTPS-origin, non-legacy policy.
func SitePolicy(sites []string) (extwire.BrowserSitePolicy, error) {
	if len(sites) == 0 {
		return extwire.BrowserSitePolicy{}, errors.New("agent browser calls require an explicit site allowlist")
	}
	seen := make(map[string]bool, len(sites))
	out := make([]string, 0, len(sites))
	for _, raw := range sites {
		origin, err := browsersite.ParseOrigin(raw)
		if err != nil {
			return extwire.BrowserSitePolicy{}, fmt.Errorf("agent browser allowed site is invalid: %w", err)
		}
		if !seen[origin] {
			seen[origin] = true
			out = append(out, origin)
		}
	}
	sort.Strings(out)
	return extwire.BrowserSitePolicy{Sites: out}, nil
}

// ValidateSitePolicy rejects legacy fallback, empty allowlists and non-canonical origins.
func ValidateSitePolicy(policy extwire.BrowserSitePolicy) error {
	if policy.Legacy {
		return errors.New("agent browser calls must not use legacy site policy")
	}
	if len(policy.Sites) == 0 {
		return errors.New("agent browser calls require an explicit site allowlist")
	}
	for _, raw := range policy.Sites {
		origin, err := browsersite.ParseOrigin(raw)
		if err != nil || origin != raw {
			return errors.New("agent browser allowed sites must be canonical HTTPS origins")
		}
	}
	return nil
}

// ReadOnlyLookScript is the fixed snapshot script for agent.browser.look. It never navigates,
// clicks, fills, reads cookies or runs caller-supplied script text.
func ReadOnlyLookScript(full bool) string {
	scope := "only_within_viewport"
	if full {
		scope = "full_page"
	}
	return `const __snapshot = await page.snapshot({ scope: "` + scope + `" }); return { snapshot: __snapshot, url: await page.url(), title: await page.title() };`
}

var registryOnce = sync.OnceValue(func() *permissionmodel.CapabilityRegistry {
	r, err := permissionmodel.NewCapabilityRegistry()
	if err != nil {
		panic(err)
	}
	if err := permissionmodel.RegisterAgentBrowserCapabilities(r); err != nil {
		panic(err)
	}
	return r
})

func registry() *permissionmodel.CapabilityRegistry { return registryOnce() }

func emitAudit(logf func(string, ...any), rec auditRecord) {
	if logf == nil {
		return
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return
	}
	logf("agent-browser audit %s", raw)
}

func setAuditResult(rec *auditRecord, res permissionmodel.EvalResult) {
	rec.strictestTrack = string(res.StrictestTrack)
	rec.triggerCeiling = string(res.TriggerCeiling)
	rec.outcome = string(res.Outcome)
	rec.reasonCode = string(res.ReasonCode)
	rec.effectiveCeiling = string(res.EffectiveCeiling)
	rec.matchedRuleID = string(res.MatchedRuleID)
	rec.requiresAudit = res.RequiresAudit
	rec.stepUpRequired = res.StepUpRequired
}

// Serve validates, evaluates through the RFC #51621 permission model and runs one read-only call.
func Serve(ctx context.Context, req Request, bridge Bridge) (result proto.ToolResult) {
	start := time.Now()
	audit := auditRecord{
		action: req.action, callerMachine: req.callerMachine, sessionID: req.sessionID,
		runtimeID: req.runtimeID, targetMachine: req.targetMachine, slot: req.slot,
		triggerSource: string(req.trigger.Source), provenance: string(req.trigger.Provenance),
	}
	defer func() {
		audit.durationMS = time.Since(start).Milliseconds()
		emitAudit(bridge.logf, audit)
	}()
	fail := func(reason, message string) proto.ToolResult {
		if audit.reasonCode == "" {
			audit.reasonCode = reason
		}
		if audit.outcome == "" {
			audit.outcome = string(permissionmodel.OutcomeDeny)
		}
		return proto.TextResult(message, true)
	}
	if req.guest {
		return fail("deny_guest_session", "agent browser tools are not available in guest sessions")
	}
	if !idRe.MatchString(req.sessionID) || !idRe.MatchString(req.runtimeID) || !idRe.MatchString(req.callerMachine) {
		return fail("deny_invalid_caller", "agent browser requires a verified runtime and session")
	}
	switch req.action {
	case permissionmodel.AgentBrowserActionMachines, permissionmodel.AgentBrowserActionLook:
	default:
		return fail("deny_agent_browser_unregistered_action", "agent browser action is not available")
	}
	if err := permissionmodel.ValidatePolicy(req.policy); err != nil {
		return fail("deny_invalid_policy", "agent browser policy is unavailable")
	}
	res := permissionmodel.EvaluateAgentBrowser(permissionmodel.EvalRequest{
		Trigger:          req.trigger,
		Action:           req.action,
		Target:           lookupTarget(req),
		InheritedCeiling: req.inherited,
	}, req.policy, registry())
	setAuditResult(&audit, res)
	if res.Outcome != permissionmodel.OutcomeAllow && res.Outcome != permissionmodel.OutcomeAllowAudit {
		return fail(string(res.ReasonCode), "agent browser "+req.action+" denied ("+string(res.ReasonCode)+")")
	}
	if bridge.backends == nil {
		return fail("deny_bridge_unavailable", "agent browser bridge is unavailable")
	}
	if req.action == permissionmodel.AgentBrowserActionMachines {
		return serveMachines(ctx, req, bridge, &audit)
	}
	return serveLook(ctx, req, bridge, &audit)
}

func lookupTarget(req Request) string {
	if req.action == permissionmodel.AgentBrowserActionLook || strings.TrimSpace(req.targetMachine) != "" {
		return strings.TrimSpace(req.targetMachine)
	}
	return ""
}

func serveMachines(ctx context.Context, req Request, bridge Bridge, audit *auditRecord) proto.ToolResult {
	type machineEntry struct {
		MachineID string `json:"machine_id"`
		Name      string `json:"name"`
		Backend   string `json:"backend"`
		Online    bool   `json:"online"`
		Ready     bool   `json:"ready"`
	}
	entries := []machineEntry{}
	for _, b := range bridge.backends() {
		if b == nil || !b.Guarded() {
			continue
		}
		machines, err := b.Machines(ctx)
		if err != nil {
			audit.reasonCode = "deny_backend_error"
			audit.outcome = string(permissionmodel.OutcomeDeny)
			return proto.TextResult("agent browser machines are temporarily unavailable", true)
		}
		for _, m := range machines {
			if bridge.capable == nil || !bridge.capable(m.MachineID) {
				continue
			}
			entries = append(entries, machineEntry{
				MachineID: m.MachineID, Name: m.Name, Backend: m.Backend, Online: m.Online, Ready: m.Ready,
			})
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].MachineID < entries[j].MachineID })
	raw, err := json.Marshal(map[string]any{"machines": entries})
	if err != nil {
		audit.reasonCode = "deny_encode_failed"
		audit.outcome = string(permissionmodel.OutcomeDeny)
		return proto.TextResult("agent browser machines are unavailable", true)
	}
	return proto.TextResult(string(raw), false)
}

func serveLook(ctx context.Context, req Request, bridge Bridge, audit *auditRecord) proto.ToolResult {
	fail := func(reason, message string) proto.ToolResult {
		audit.reasonCode = reason
		audit.outcome = string(permissionmodel.OutcomeDeny)
		return proto.TextResult(message, true)
	}
	target := strings.TrimSpace(req.targetMachine)
	if target == "" {
		return fail("deny_missing_machine", "give the machine to look at")
	}
	slot := strings.TrimSpace(req.slot)
	if slot == "" {
		slot = "main"
	}
	if !slotRe.MatchString(slot) {
		return fail("deny_invalid_slot", "slot must match [a-z0-9][a-z0-9_-]{0,31}")
	}
	policy, err := SitePolicy(req.allowedSites)
	if err != nil {
		return fail("deny_site_allowlist", err.Error())
	}
	if err := ValidateSitePolicy(policy); err != nil {
		return fail("deny_site_allowlist", err.Error())
	}
	var chosen Backend
	var entry wire.BrowserMachine
	for _, b := range bridge.backends() {
		if b == nil || !b.Guarded() {
			continue
		}
		machines, err := b.Machines(ctx)
		if err != nil {
			return fail("deny_backend_error", "agent browser machine lookup is temporarily unavailable")
		}
		for _, m := range machines {
			if m.MachineID != target && !strings.EqualFold(strings.TrimSpace(m.Name), target) {
				continue
			}
			if chosen != nil {
				return fail("deny_ambiguous_machine", "machine name is ambiguous; use the machine id")
			}
			chosen, entry = b, m
		}
	}
	if chosen == nil {
		return fail("deny_machine_unavailable", "no browser machine is available for read-only agent access")
	}
	if bridge.capable == nil || !bridge.capable(entry.MachineID) {
		return fail("browser_site_guard_unavailable", "browser_site_guard_unavailable: the paired computer's node cannot enforce browser site allowlists; update Persona Link on that computer")
	}
	audit.targetMachine, audit.slot, audit.backend = entry.MachineID, slot, chosen.Name()
	out, err := chosen.Run(ctx, AgentRunPrefix+req.sessionID, entry.MachineID, slot, ReadOnlyLookScript(req.full), policy)
	if err != nil {
		return fail("deny_browser_error", err.Error())
	}
	if out.Error != "" {
		return fail("deny_browser_error", out.Error)
	}
	raw := out.Output
	var parsed struct {
		Error string `json:"error"`
	}
	isError := len(raw) > 0 && json.Unmarshal([]byte(raw), &parsed) == nil && strings.TrimSpace(parsed.Error) != ""
	if isError {
		audit.reasonCode = "browser_page_error"
	}
	return proto.TextResult(raw, isError)
}
