// Package agentbrowser holds the standalone coding Agent browser bridge policy gate, the guarded
// backend contract it executes through, the active task-space tracker and revocation cleanup, the
// chunked download transfer helpers, and the shared browser session namespace and backend registry
// helpers. It is pure apart from the injected Bridge callbacks.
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

	// RevokeAction is the internal node to Hub control action that actively closes tracked
	// agent-<hash>-<slot> task spaces when the node gate bumps its revocation generation.
	RevokeAction = "agent.browser.revoke"

	// MaxRunTimeoutMS bounds one agent_browser_run script timeout.
	MaxRunTimeoutMS = 120000
	// DefaultRunTimeoutMS is used when the caller asks for 0 ms.
	DefaultRunTimeoutMS = 60000
	// CloseTaskSpaceTimeoutMS bounds the active cleanup script.
	CloseTaskSpaceTimeoutMS = 30000
	// CloseTaskSpaceScript closes the tabs of the agent task space without touching other spaces.
	CloseTaskSpaceScript = `await task.finish({ keep: [] }); return null;`
)

// Revocation reasons accepted for active task-space cleanup.
const (
	RevokeReasonKillSwitch      = "kill_switch"
	RevokeReasonGateOff         = "gate_off"
	RevokeReasonPolicyDowngrade = "policy_downgrade"
	RevokeReasonSessionClosed   = "session_closed"
	RevokeReasonMachineDisabled = "machine_disabled"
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
	Run(ctx context.Context, extID, machineID, slot, script string, timeoutMS int, policy extwire.BrowserSitePolicy) (wire.BrowserRunResult, error)
}

type adaptedBackend struct {
	name     string
	guarded  bool
	machines func(ctx context.Context) ([]wire.BrowserMachine, error)
	run      func(ctx context.Context, extID string, p wire.BrowserRunParams, policy extwire.BrowserSitePolicy) (wire.BrowserRunResult, error)
}

// AdaptBackend adapts an extension manager BrowserBackend into the guarded agent Backend contract.
// guarded must be computed by the extension manager from the unexported site-guard marker so
// external backends cannot claim it.
func AdaptBackend(name string, guarded bool, machines func(ctx context.Context) ([]wire.BrowserMachine, error), run func(ctx context.Context, extID string, p wire.BrowserRunParams, policy extwire.BrowserSitePolicy) (wire.BrowserRunResult, error)) Backend {
	return adaptedBackend{name: name, guarded: guarded, machines: machines, run: run}
}

func (a adaptedBackend) Name() string  { return a.name }
func (a adaptedBackend) Guarded() bool { return a.guarded }

func (a adaptedBackend) Machines(ctx context.Context) ([]wire.BrowserMachine, error) {
	if !a.Guarded() {
		return nil, errors.New("agent browser backend " + a.name + " cannot enforce browser site allowlists")
	}
	return a.machines(ctx)
}

func (a adaptedBackend) Run(ctx context.Context, extID, machineID, slot, script string, timeoutMS int, policy extwire.BrowserSitePolicy) (wire.BrowserRunResult, error) {
	if !a.Guarded() {
		return wire.BrowserRunResult{}, errors.New("agent browser backend " + a.name + " cannot enforce browser site allowlists")
	}
	if policy.Legacy {
		return wire.BrowserRunResult{}, errors.New("agent browser calls must not use legacy site policy")
	}
	return a.run(ctx, extID, wire.BrowserRunParams{MachineID: machineID, Slot: slot, Script: script, TimeoutMs: timeoutMS}, policy)
}

// Bridge supplies the extension manager's guarded backends, node capability lookup, node callbacks and log sink.
type Bridge struct {
	backends    func() []Backend
	capable     func(machineID string) bool
	logf        func(format string, args ...any)
	tracker     *Tracker
	nodeResolve func(name string) (machineID string, online bool, ok bool)
	nodeBuiltin func(ctx context.Context, machineID, method string, params any, out any) error
	nodeCall    func(ctx context.Context, machineID, method string, params any, out any) error
	runtime     *policyRuntime
}

// NewBridge builds the guarded backend bridge used by the extension manager.
func NewBridge(backends func() []Backend, capable func(machineID string) bool, logf func(format string, args ...any)) Bridge {
	return Bridge{backends: backends, capable: capable, logf: logf, tracker: NewTracker()}
}

// WithTracker shares one active task-space tracker across requests.
func (b Bridge) WithTracker(t *Tracker) Bridge {
	if t != nil {
		b.tracker = t
	}
	return b
}

// WithNodeHost attaches node callbacks for downloads and cleanup.
func (b Bridge) WithNodeHost(resolve func(name string) (machineID string, online bool, ok bool), builtin func(ctx context.Context, machineID, method string, params any, out any) error, call func(ctx context.Context, machineID, method string, params any, out any) error) Bridge {
	b.nodeResolve, b.nodeBuiltin, b.nodeCall = resolve, builtin, call
	return b
}

var sharedTrackers sync.Map

// SharedTracker returns the process-wide tracker for a stable owner key (for example a manager pointer).
func SharedTracker(key any) *Tracker {
	if t, ok := sharedTrackers.Load(key); ok {
		return t.(*Tracker)
	}
	t := NewTracker()
	actual, _ := sharedTrackers.LoadOrStore(key, t)
	return actual.(*Tracker)
}

// trackedSpace is one active agent-<hash>-<slot> task space that revocation must close.
type trackedSpace struct {
	MachineID  string
	SessionID  string
	Slot       string
	ExtID      string
	TaskSpace  string
	Backend    string
	Policy     extwire.BrowserSitePolicy
	RecordedAt time.Time
}

// Tracker records active agent task spaces and claims them atomically for cleanup.
type Tracker struct {
	mu     sync.Mutex
	spaces map[string]trackedSpace
	epoch  uint64
}

// NewTracker builds an empty active task-space tracker.
func NewTracker() *Tracker {
	return &Tracker{spaces: map[string]trackedSpace{}}
}

func taskSpaceKey(machineID, taskSpace string) string { return machineID + "\x00" + taskSpace }

// Epoch returns the current revocation epoch. Every claim bumps the epoch even when it matched no
// tracked space, so a concurrent request can never track a space after a revocation snapshot.
func (t *Tracker) Epoch() uint64 {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.epoch
}

// track records sp atomically only while the revocation epoch is still startEpoch. A racing
// revocation that advanced the epoch makes the request fail closed before any browser call runs.
func (t *Tracker) track(sp trackedSpace, startEpoch uint64) bool {
	if t == nil || sp.MachineID == "" || sp.TaskSpace == "" {
		return false
	}
	sp.Policy = extwire.BrowserSitePolicy{Sites: slices.Clone(sp.Policy.Sites), Legacy: sp.Policy.Legacy, ReadOnly: sp.Policy.ReadOnly}
	sp.RecordedAt = time.Now()
	t.mu.Lock()
	if t.epoch != startEpoch {
		t.mu.Unlock()
		return false
	}
	if t.spaces == nil {
		t.spaces = map[string]trackedSpace{}
	}
	t.spaces[taskSpaceKey(sp.MachineID, sp.TaskSpace)] = sp
	t.mu.Unlock()
	return true
}

func (t *Tracker) forget(machineID, taskSpace string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	delete(t.spaces, taskSpaceKey(machineID, taskSpace))
	t.mu.Unlock()
}

func (t *Tracker) claim(match func(trackedSpace) bool) []trackedSpace {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []trackedSpace
	for key, sp := range t.spaces {
		if match(sp) {
			out = append(out, sp)
			delete(t.spaces, key)
		}
	}
	t.epoch++
	sort.Slice(out, func(i, j int) bool {
		if out[i].MachineID != out[j].MachineID {
			return out[i].MachineID < out[j].MachineID
		}
		return out[i].TaskSpace < out[j].TaskSpace
	})
	return out
}

func (t *Tracker) restore(sp trackedSpace) {
	if t == nil {
		return
	}
	t.mu.Lock()
	if t.spaces == nil {
		t.spaces = map[string]trackedSpace{}
	}
	if _, exists := t.spaces[taskSpaceKey(sp.MachineID, sp.TaskSpace)]; !exists {
		t.spaces[taskSpaceKey(sp.MachineID, sp.TaskSpace)] = sp
	}
	t.mu.Unlock()
}

// Len returns the number of tracked active task spaces.
func (t *Tracker) Len() int {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.spaces)
}

// Active returns a stable snapshot of tracked active task spaces.
func (t *Tracker) Active() []trackedSpace {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]trackedSpace, 0, len(t.spaces))
	for _, sp := range t.spaces {
		sp.Policy = extwire.BrowserSitePolicy{Sites: slices.Clone(sp.Policy.Sites), Legacy: sp.Policy.Legacy, ReadOnly: sp.Policy.ReadOnly}
		out = append(out, sp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].MachineID != out[j].MachineID {
			return out[i].MachineID < out[j].MachineID
		}
		return out[i].TaskSpace < out[j].TaskSpace
	})
	return out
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
	script        string
	timeoutMS     int
	filename      string
	workspaceRoot string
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
func (r Request) WithScript(script string) Request                       { r.script = script; return r }
func (r Request) WithTimeoutMS(ms int) Request                           { r.timeoutMS = ms; return r }
func (r Request) WithFilename(name string) Request                       { r.filename = name; return r }
func (r Request) WithWorkspaceRoot(root string) Request                  { r.workspaceRoot = root; return r }

// Read accessors for the immutable request fields.
func (r Request) Action() string                            { return r.action }
func (r Request) CallerMachine() string                     { return r.callerMachine }
func (r Request) SessionID() string                         { return r.sessionID }
func (r Request) RuntimeID() string                         { return r.runtimeID }
func (r Request) TargetMachine() string                     { return r.targetMachine }
func (r Request) Slot() string                              { return r.slot }
func (r Request) Full() bool                                { return r.full }
func (r Request) AllowedSites() []string                    { return slices.Clone(r.allowedSites) }
func (r Request) Script() string                            { return r.script }
func (r Request) TimeoutMS() int                            { return r.timeoutMS }
func (r Request) Filename() string                          { return r.filename }
func (r Request) WorkspaceRoot() string                     { return r.workspaceRoot }
func (r Request) Policy() permissionmodel.Policy            { return r.policy }
func (r Request) Trigger() permissionmodel.TriggerContext   { return r.trigger }
func (r Request) InheritedCeiling() permissionmodel.Outcome { return r.inherited }
func (r Request) Guest() bool                               { return r.guest }

// Revocation requests active cleanup of tracked agent task spaces.
type Revocation struct {
	reason     string
	sessionID  string
	machineID  string
	taskSpaces []string
	global     bool
}

// NewRevocation validates and builds a revocation request for active task-space cleanup.
func NewRevocation(reason, sessionID, machineID string, taskSpaces []string) (Revocation, error) {
	r := Revocation{reason: reason, sessionID: sessionID, machineID: machineID, taskSpaces: slices.Clone(taskSpaces)}
	if err := r.Validate(); err != nil {
		return Revocation{}, err
	}
	return r, nil
}

// Reason returns the closed revocation reason.
func (r Revocation) Reason() string { return r.reason }

// SessionID returns the optional session scope.
func (r Revocation) SessionID() string { return r.sessionID }

// MachineID returns the optional machine scope.
func (r Revocation) MachineID() string { return r.machineID }

// TaskSpaces returns a copy of the optional task-space scope.
func (r Revocation) TaskSpaces() []string { return slices.Clone(r.taskSpaces) }

// ValidRevocationReason reports whether reason is one of the closed revocation reasons.
func ValidRevocationReason(reason string) bool {
	switch reason {
	case RevokeReasonKillSwitch, RevokeReasonGateOff, RevokeReasonPolicyDowngrade,
		RevokeReasonSessionClosed, RevokeReasonMachineDisabled:
		return true
	}
	return false
}

// Validate checks the closed revocation reason and target scoping.
func (r Revocation) Validate() error {
	if !ValidRevocationReason(r.reason) {
		return errors.New("agent browser revocation reason is invalid")
	}
	if r.global {
		if r.reason != RevokeReasonKillSwitch && r.reason != RevokeReasonGateOff {
			return errors.New("agent browser global revocation reason is invalid")
		}
		if r.sessionID != "" || r.machineID != "" || len(r.taskSpaces) != 0 {
			return errors.New("agent browser global revocation cannot be scoped")
		}
		return nil
	}
	if r.sessionID != "" && !idRe.MatchString(r.sessionID) {
		return errors.New("agent browser revocation session is invalid")
	}
	if r.machineID != "" && (len(r.machineID) > 128 || strings.ContainsAny(r.machineID, "\x00\r\n")) {
		return errors.New("agent browser revocation machine is invalid")
	}
	for _, ts := range r.taskSpaces {
		if !agentTaskSpaceRe.MatchString(ts) {
			return errors.New("agent browser revocation task space is invalid")
		}
	}
	if r.sessionID == "" && r.machineID == "" && len(r.taskSpaces) == 0 {
		return errors.New("agent browser revocation requires a session, machine or task space scope")
	}
	return nil
}

var agentTaskSpaceRe = lazyre.New(`^agent-[0-9a-f]{24}-[a-z0-9][a-z0-9_-]{0,31}$`)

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
	runClass         string
	timeoutMS        int
	closedCount      int
	failedCount      int
	requiresAudit    bool
	stepUpRequired   bool
	cardOutcome      string
	takeoverKind     string
	credentialDomain string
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
	if a.runClass != "" {
		m["run_class"] = a.runClass
	}
	if a.timeoutMS > 0 {
		m["timeout_ms"] = a.timeoutMS
	}
	if a.closedCount > 0 {
		m["closed_count"] = a.closedCount
	}
	if a.failedCount > 0 {
		m["failed_count"] = a.failedCount
	}
	if a.requiresAudit {
		m["requires_audit"] = true
	}
	if a.stepUpRequired {
		m["step_up_required"] = true
	}
	if a.cardOutcome != "" {
		m["card_outcome"] = a.cardOutcome
	}
	if a.takeoverKind != "" {
		m["takeover_kind"] = a.takeoverKind
	}
	if a.credentialDomain != "" {
		m["credential_domain"] = a.credentialDomain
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

func runRegistry(class runClassification) (*permissionmodel.CapabilityRegistry, error) {
	desc, err := permissionmodel.AgentBrowserRunDescriptor(class.readOnly(), class.subDomains()...)
	if err != nil {
		return nil, err
	}
	r, err := permissionmodel.NewCapabilityRegistry()
	if err != nil {
		return nil, err
	}
	if err := permissionmodel.RegisterAgentBrowserCapabilities(r); err != nil {
		return nil, err
	}
	if err := r.Register(desc); err != nil {
		return nil, err
	}
	return r, nil
}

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

func evaluateOutcomeAllowed(res permissionmodel.EvalResult) bool {
	return res.Outcome == permissionmodel.OutcomeAllow || res.Outcome == permissionmodel.OutcomeAllowAudit
}

func outcomeFailureMessage(action string, res permissionmodel.EvalResult) string {
	switch res.Outcome {
	case permissionmodel.OutcomeConfirm:
		return "agent browser " + action + " requires owner confirmation (" + string(res.ReasonCode) + "); the standalone Agent cannot auto-approve"
	case permissionmodel.OutcomeIsolate:
		return "agent browser " + action + " requires owner isolation (" + string(res.ReasonCode) + "); the standalone Agent cannot proceed"
	case permissionmodel.OutcomeDeny:
		return "agent browser " + action + " denied (" + string(res.ReasonCode) + ")"
	default:
		return "agent browser " + action + " denied (" + string(res.ReasonCode) + ")"
	}
}

// Serve validates, evaluates through the RFC #51621 permission model and runs one call.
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
	case permissionmodel.AgentBrowserActionMachines, permissionmodel.AgentBrowserActionLook,
		permissionmodel.AgentBrowserActionRun, permissionmodel.AgentBrowserActionDownload:
	case permissionmodel.AgentBrowserActionPolicyChange, permissionmodel.AgentBrowserActionCookieAccess:
		res := permissionmodel.EvaluateAgentBrowser(permissionmodel.EvalRequest{
			Trigger: req.trigger, Action: req.action, Target: lookupTarget(req), InheritedCeiling: req.inherited,
		}, req.policy, registry())
		setAuditResult(&audit, res)
		if req.action == permissionmodel.AgentBrowserActionPolicyChange {
			audit.credentialDomain = "policy_settings_mutation"
		}
		return fail(string(res.ReasonCode), outcomeFailureMessage(req.action, res))
	default:
		return fail("deny_agent_browser_unregistered_action", "agent browser action is not available")
	}
	if reason, message := bridge.gateRequestPolicy(&req); reason != "" {
		return fail(reason, message)
	}
	if store := bridge.policyStore(); store != nil {
		var (
			release func()
			ok      bool
		)
		ctx, release, ok = store.beginFlight(ctx)
		if !ok {
			return fail("deny_policy_disabled", "agent browser policy is disabled")
		}
		defer release()
	}
	if err := permissionmodel.ValidatePolicy(req.policy); err != nil {
		return fail("deny_invalid_policy", "agent browser policy is unavailable")
	}
	if req.action == permissionmodel.AgentBrowserActionRun {
		return serveRun(ctx, req, bridge, &audit)
	}
	if req.action == permissionmodel.AgentBrowserActionDownload {
		return serveDownload(ctx, req, bridge, &audit)
	}
	if req.action == permissionmodel.AgentBrowserActionLook {
		if sites, err := SitePolicy(req.allowedSites); err != nil {
			if bridge.policyStore() != nil {
				return fail("deny_site_allowlist", err.Error())
			}
		} else if reason := bridge.originsPolicyReason(sites.Sites); reason != "" {
			return fail(reason, "the requested site is outside the agent browser policy allowed origins")
		}
	}
	res := permissionmodel.EvaluateAgentBrowser(permissionmodel.EvalRequest{
		Trigger:          req.trigger,
		Action:           req.action,
		Target:           lookupTarget(req),
		InheritedCeiling: req.inherited,
	}, req.policy, registry())
	setAuditResult(&audit, res)
	if !evaluateOutcomeAllowed(res) {
		if res.Outcome == permissionmodel.OutcomeConfirm || res.Outcome == permissionmodel.OutcomeIsolate {
			if tr, stop := handleStructuredOutcome(ctx, req, res, bridge, req.action, req.allowedSites, "", "", &audit); stop {
				return tr
			}
		} else {
			revokeSessionSpacesOnDowngrade(ctx, req.sessionID, bridge)
			return fail(string(res.ReasonCode), outcomeFailureMessage(req.action, res))
		}
	}
	if bridge.backends == nil {
		return fail("deny_bridge_unavailable", "agent browser bridge is unavailable")
	}
	if req.action == permissionmodel.AgentBrowserActionMachines {
		return serveMachines(ctx, req, bridge, &audit)
	}
	return serveLook(ctx, req, bridge, &audit)
}

// revokeSessionSpacesOnDowngrade actively closes tracked task spaces for a session whose attempts
// are now denied, requires confirmation or requires isolation after a policy downgrade.
func revokeSessionSpacesOnDowngrade(ctx context.Context, sessionID string, bridge Bridge) {
	if bridge.tracker == nil || sessionID == "" {
		return
	}
	if rev, err := NewRevocation(RevokeReasonPolicyDowngrade, sessionID, "", nil); err == nil {
		_ = ServeRevocation(ctx, rev, bridge)
	}
}

func serveRun(ctx context.Context, req Request, bridge Bridge, audit *auditRecord) proto.ToolResult {
	startEpoch := bridge.tracker.Epoch()
	fail := func(reason, message string) proto.ToolResult {
		audit.reasonCode = reason
		audit.outcome = string(permissionmodel.OutcomeDeny)
		return proto.TextResult(message, true)
	}
	target := strings.TrimSpace(req.targetMachine)
	if target == "" {
		return fail("deny_missing_machine", "give the machine to run on")
	}
	slot, err := normalizeSlot(req.slot)
	if err != nil {
		return fail("deny_invalid_slot", err.Error())
	}
	policy, err := SitePolicy(req.allowedSites)
	if err != nil {
		return fail("deny_site_allowlist", err.Error())
	}
	if err := ValidateSitePolicy(policy); err != nil {
		return fail("deny_site_allowlist", err.Error())
	}
	if reason := bridge.originsPolicyReason(policy.Sites); reason != "" {
		return fail(reason, "the requested site is outside the agent browser policy allowed origins")
	}
	class, err := classifyRunScript(req.script, policy)
	if err != nil {
		return fail("deny_run_script", err.Error())
	}
	timeoutMS, err := normalizeRunTimeout(req.timeoutMS)
	if err != nil {
		return fail("deny_run_timeout", err.Error())
	}
	audit.runClass = string(class.class)
	audit.timeoutMS = timeoutMS
	runReg, err := runRegistry(class)
	if err != nil {
		return fail("deny_run_classification", "agent browser run classification is unavailable")
	}
	res := permissionmodel.EvaluateAgentBrowser(permissionmodel.EvalRequest{
		Trigger:          req.trigger,
		Action:           permissionmodel.AgentBrowserActionRun,
		Target:           target,
		InheritedCeiling: req.inherited,
	}, req.policy, runReg)
	setAuditResult(audit, res)
	if !evaluateOutcomeAllowed(res) {
		if res.Outcome == permissionmodel.OutcomeConfirm || res.Outcome == permissionmodel.OutcomeIsolate {
			var dc proto.DecisionClass
			if res.Outcome == permissionmodel.OutcomeConfirm && class.credentials {
				dc = proto.DecisionInPerson
			}
			if tr, stop := handleStructuredOutcome(ctx, req, res, bridge, permissionmodel.AgentBrowserActionRun, policy.Sites, dc, string(class.class), audit); stop {
				return tr
			}
		} else {
			revokeSessionSpacesOnDowngrade(ctx, req.sessionID, bridge)
			return fail(string(res.ReasonCode), outcomeFailureMessage(permissionmodel.AgentBrowserActionRun, res))
		}
	}
	if bridge.backends == nil {
		return fail("deny_bridge_unavailable", "agent browser bridge is unavailable")
	}
	chosen, entry, code, message := chooseGuardedBackend(ctx, target, bridge)
	if chosen == nil {
		return fail(code, message)
	}
	if reason := bridge.machinePolicyReason(entry.MachineID); reason != "" {
		return fail(reason, "agent browser policy does not enable this machine")
	}
	audit.targetMachine, audit.slot, audit.backend = entry.MachineID, slot, chosen.Name()
	space := trackedSpace{
		MachineID: entry.MachineID, SessionID: req.sessionID, Slot: slot,
		ExtID: AgentRunPrefix + req.sessionID, TaskSpace: AgentSessionName(req.sessionID, slot),
		Backend: chosen.Name(), Policy: policy,
	}
	if !bridge.tracker.track(space, startEpoch) {
		return fail("deny_revocation_fenced", "agent browser run was revoked before it started")
	}
	execPolicy := policy
	execPolicy.ReadOnly = class.readOnly()
	out, err := chosen.Run(ctx, space.ExtID, entry.MachineID, slot, req.script, timeoutMS, execPolicy)
	if bridge.tracker.Epoch() != startEpoch {
		reclaimTrackedSpace(ctx, space, bridge)
		return fail("deny_revocation_fenced", "agent browser run was revoked while it was running")
	}
	if err != nil {
		return fail("deny_browser_error", "agent browser run failed: "+boundedError(err))
	}
	if out.Error != "" {
		return fail("deny_browser_error", "agent browser run failed: "+boundedError(errors.New(out.Error)))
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

func normalizeSlot(raw string) (string, error) {
	slot := strings.TrimSpace(raw)
	if slot == "" {
		slot = "main"
	}
	if !slotRe.MatchString(slot) {
		return "", errors.New("slot must match [a-z0-9][a-z0-9_-]{0,31}")
	}
	return slot, nil
}

func normalizeRunTimeout(ms int) (int, error) {
	if ms < 0 || ms > MaxRunTimeoutMS {
		return 0, fmt.Errorf("timeout_ms must be between 0 and %d", MaxRunTimeoutMS)
	}
	if ms == 0 {
		return DefaultRunTimeoutMS, nil
	}
	return ms, nil
}

func boundedError(err error) string {
	if err == nil {
		return "browser failure"
	}
	msg := err.Error()
	if len(msg) > 160 {
		msg = msg[:160]
	}
	return msg
}

func chooseGuardedBackend(ctx context.Context, target string, bridge Bridge) (Backend, wire.BrowserMachine, string, string) {
	var chosen Backend
	var entry wire.BrowserMachine
	for _, b := range bridge.backends() {
		if b == nil || !b.Guarded() {
			continue
		}
		machines, err := b.Machines(ctx)
		if err != nil {
			return nil, wire.BrowserMachine{}, "deny_backend_error", "agent browser machine lookup is temporarily unavailable"
		}
		for _, m := range machines {
			if m.MachineID != target && !strings.EqualFold(strings.TrimSpace(m.Name), target) {
				continue
			}
			if chosen != nil {
				return nil, wire.BrowserMachine{}, "deny_ambiguous_machine", "machine name is ambiguous; use the machine id"
			}
			chosen, entry = b, m
		}
	}
	if chosen == nil {
		return nil, wire.BrowserMachine{}, "deny_machine_unavailable", "no browser machine is available for agent access"
	}
	if bridge.capable == nil || !bridge.capable(entry.MachineID) {
		return nil, wire.BrowserMachine{}, "browser_site_guard_unavailable", "browser_site_guard_unavailable: the paired computer's node cannot enforce browser site allowlists; update Persona Link on that computer"
	}
	return chosen, entry, "", ""
}

func lookupTarget(req Request) string {
	if req.action == permissionmodel.AgentBrowserActionMachines {
		return ""
	}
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
			if bridge.capable == nil || !bridge.capable(m.MachineID) || !bridge.machinePolicyAllowed(m.MachineID) {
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
	startEpoch := bridge.tracker.Epoch()
	fail := func(reason, message string) proto.ToolResult {
		audit.reasonCode = reason
		audit.outcome = string(permissionmodel.OutcomeDeny)
		return proto.TextResult(message, true)
	}
	target := strings.TrimSpace(req.targetMachine)
	if target == "" {
		return fail("deny_missing_machine", "give the machine to look at")
	}
	slot, err := normalizeSlot(req.slot)
	if err != nil {
		return fail("deny_invalid_slot", err.Error())
	}
	policy, err := SitePolicy(req.allowedSites)
	if err != nil {
		return fail("deny_site_allowlist", err.Error())
	}
	if err := ValidateSitePolicy(policy); err != nil {
		return fail("deny_site_allowlist", err.Error())
	}
	chosen, entry, code, message := chooseGuardedBackend(ctx, target, bridge)
	if chosen == nil {
		return fail(code, message)
	}
	if reason := bridge.machinePolicyReason(entry.MachineID); reason != "" {
		return fail(reason, "agent browser policy does not enable this machine")
	}
	audit.targetMachine, audit.slot, audit.backend = entry.MachineID, slot, chosen.Name()
	space := trackedSpace{
		MachineID: entry.MachineID, SessionID: req.sessionID, Slot: slot,
		ExtID: AgentRunPrefix + req.sessionID, TaskSpace: AgentSessionName(req.sessionID, slot),
		Backend: chosen.Name(), Policy: policy,
	}
	if !bridge.tracker.track(space, startEpoch) {
		return fail("deny_revocation_fenced", "agent browser look was revoked before it started")
	}
	lookPolicy := policy
	lookPolicy.ReadOnly = true
	lookTimeout := DefaultRunTimeoutMS
	out, err := chosen.Run(ctx, space.ExtID, entry.MachineID, slot, ReadOnlyLookScript(req.full), lookTimeout, lookPolicy)
	if bridge.tracker.Epoch() != startEpoch {
		reclaimTrackedSpace(ctx, space, bridge)
		return fail("deny_revocation_fenced", "agent browser look was revoked while it was running")
	}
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

func serveDownload(ctx context.Context, req Request, bridge Bridge, audit *auditRecord) proto.ToolResult {
	fail := func(reason, message string) proto.ToolResult {
		audit.reasonCode = reason
		audit.outcome = string(permissionmodel.OutcomeDeny)
		return proto.TextResult(message, true)
	}
	target := strings.TrimSpace(req.targetMachine)
	if target == "" {
		return fail("deny_missing_machine", "give the machine to fetch the download from")
	}
	slot, err := normalizeSlot(req.slot)
	if err != nil {
		return fail("deny_invalid_slot", err.Error())
	}
	if !ValidDownloadFilename(req.filename) {
		return fail("deny_download_filename", "give the exact filename in the agent task space, without a directory")
	}
	policy, err := SitePolicy(req.allowedSites)
	if err != nil {
		return fail("deny_site_allowlist", err.Error())
	}
	if err := ValidateSitePolicy(policy); err != nil {
		return fail("deny_site_allowlist", err.Error())
	}
	if reason := bridge.originsPolicyReason(policy.Sites); reason != "" {
		return fail(reason, "the requested site is outside the agent browser policy allowed origins")
	}
	workspaceRoot, err := NormalizeWorkspaceRoot(req.workspaceRoot)
	if err != nil {
		return fail("deny_workspace_unavailable", "agent browser downloads require the caller session's authorized workspace")
	}
	destPath, err := WorkspaceDestination(workspaceRoot, req.filename)
	if err != nil {
		return fail("deny_workspace_unavailable", "the download destination is outside the caller's workspace")
	}
	res := permissionmodel.EvaluateAgentBrowser(permissionmodel.EvalRequest{
		Trigger:          req.trigger,
		Action:           permissionmodel.AgentBrowserActionDownload,
		Target:           destPath,
		InheritedCeiling: req.inherited,
	}, req.policy, registry())
	setAuditResult(audit, res)
	if !evaluateOutcomeAllowed(res) {
		if res.Outcome == permissionmodel.OutcomeConfirm || res.Outcome == permissionmodel.OutcomeIsolate {
			if tr, stop := handleStructuredOutcome(ctx, req, res, bridge, permissionmodel.AgentBrowserActionDownload, policy.Sites, "", "", audit); stop {
				return tr
			}
		} else {
			revokeSessionSpacesOnDowngrade(ctx, req.sessionID, bridge)
			return fail(string(res.ReasonCode), outcomeFailureMessage(permissionmodel.AgentBrowserActionDownload, res))
		}
	}
	if bridge.nodeResolve == nil || bridge.nodeBuiltin == nil || bridge.nodeCall == nil {
		return fail("deny_bridge_unavailable", "agent browser download bridge is unavailable")
	}
	machineID, online, ok := bridge.nodeResolve(target)
	if !ok {
		return fail("deny_machine_unavailable", "no browser machine is available for agent access")
	}
	if reason := bridge.machinePolicyReason(machineID); reason != "" {
		return fail(reason, "agent browser policy does not enable this machine")
	}
	if !online {
		return fail("deny_machine_unavailable", "the browser machine is offline")
	}
	if bridge.capable == nil || !bridge.capable(machineID) {
		return fail("browser_site_guard_unavailable", "browser_site_guard_unavailable: the paired computer's node cannot enforce browser site allowlists; update Persona Link on that computer")
	}
	callerID, callerOnline, callerOK := bridge.nodeResolve(req.callerMachine)
	if !callerOK || !callerOnline {
		return fail("deny_caller_offline", "the caller's machine is unavailable for the download")
	}
	sessionName := AgentSessionName(req.sessionID, slot)
	audit.targetMachine, audit.slot = machineID, slot
	var info proto.BrowserDownloadInfo
	if err := bridge.nodeBuiltin(ctx, machineID, "browser.download_info", map[string]any{
		"filename": req.filename, "session": sessionName,
	}, &info); err != nil {
		return fail("deny_download_info", "agent browser download metadata is unavailable")
	}
	if err := ValidateDownloadInfo(info, req.filename, sessionName); err != nil {
		return fail("deny_download_metadata", "the browser machine returned invalid download metadata")
	}
	ops := downloadOps{
		begin: func(ctx context.Context, name string, size int64, sha string) (string, int, bool, bool, error) {
			var begin struct {
				UploadID   string `json:"upload_id"`
				ChunkBytes int    `json:"chunk_bytes"`
				SHA256     bool   `json:"sha256"`
				Dest       string `json:"dest"`
			}
			err := bridge.nodeCall(ctx, callerID, "file.upload.begin", map[string]any{
				"name": name, "size": size, "dest": proto.UploadDestPath, "path": destPath,
				"make_dirs": false, "sha256": sha, "session_id": req.sessionID,
			}, &begin)
			if err != nil {
				return "", 0, false, false, errors.New("start download upload on the caller machine failed")
			}
			return begin.UploadID, begin.ChunkBytes, begin.SHA256, begin.Dest == proto.UploadDestPath, nil
		},
		chunk: func(ctx context.Context, offset, length int64) (proto.BrowserDownloadChunk, error) {
			var chunk proto.BrowserDownloadChunk
			err := bridge.nodeBuiltin(ctx, machineID, "browser.download_chunk", map[string]any{
				"filename": req.filename, "session": sessionName, "offset": offset, "length": length,
			}, &chunk)
			if err != nil {
				return proto.BrowserDownloadChunk{}, fmt.Errorf("read download at byte %d from the browser machine failed", offset)
			}
			return chunk, nil
		},
		upload: func(ctx context.Context, uploadID string, offset int64, data []byte) error {
			if err := bridge.nodeCall(ctx, callerID, "file.upload.chunk", map[string]any{
				"upload_id": uploadID, "offset": offset, "data": data,
			}, nil); err != nil {
				return fmt.Errorf("upload download at byte %d to the caller machine failed", offset)
			}
			return nil
		},
		end: func(ctx context.Context, uploadID, sha string) (proto.UploadedFile, error) {
			var uploaded proto.UploadedFile
			if err := bridge.nodeCall(ctx, callerID, "file.upload.end", map[string]any{
				"upload_id": uploadID, "sha256": sha,
			}, &uploaded); err != nil {
				return proto.UploadedFile{}, errors.New("finish download upload on the caller machine failed")
			}
			return uploaded, nil
		},
		abort: func(ctx context.Context, uploadID string) {
			if err := bridge.nodeCall(ctx, callerID, "file.upload.abort", map[string]any{"upload_id": uploadID}, nil); err != nil && bridge.logf != nil {
				bridge.logf("agent-browser download upload abort failed")
			}
		},
	}
	uploaded, err := transferDownload(ctx, info, ops)
	if err != nil {
		return fail("deny_download_transfer", err.Error())
	}
	if err := ValidateUploadedDownload(uploaded, info, workspaceRoot); err != nil {
		return fail("deny_download_bounds", err.Error())
	}
	audit.outcome = string(permissionmodel.OutcomeAllowAudit)
	receipt, _ := json.Marshal(map[string]any{
		"source_machine": machineID, "dest_machine": callerID, "filename": info.Name, "path": uploaded.Path,
		"size": info.Size, "sha256": info.SHA256, "copied": true,
	})
	return proto.TextResult(string(receipt), false)
}

// ServeRevocation actively closes and reclaims tracked agent-<hash>-<slot> browser task spaces.
func ServeRevocation(ctx context.Context, rev Revocation, bridge Bridge) (result proto.ToolResult) {
	start := time.Now()
	audit := auditRecord{action: RevokeAction, sessionID: rev.sessionID, targetMachine: rev.machineID}
	defer func() {
		audit.durationMS = time.Since(start).Milliseconds()
		emitAudit(bridge.logf, audit)
	}()
	fail := func(reason, message string) proto.ToolResult {
		audit.reasonCode = reason
		audit.outcome = string(permissionmodel.OutcomeDeny)
		return proto.TextResult(message, true)
	}
	if err := rev.Validate(); err != nil {
		return fail("deny_revocation_invalid", err.Error())
	}
	if bridge.tracker == nil {
		return fail("deny_revocation_unavailable", "agent browser revocation tracker is unavailable")
	}
	taskFilter := map[string]bool{}
	for _, ts := range rev.taskSpaces {
		taskFilter[ts] = true
	}
	claimed := bridge.tracker.claim(func(sp trackedSpace) bool {
		if rev.global {
			return true
		}
		if rev.sessionID != "" && sp.SessionID != rev.sessionID {
			return false
		}
		if len(taskFilter) > 0 {
			return taskFilter[sp.TaskSpace]
		}
		if rev.machineID != "" && sp.MachineID != rev.machineID {
			return false
		}
		return true
	})
	closed, failed := 0, 0
	for _, sp := range claimed {
		if err := closeTrackedSpace(ctx, sp, bridge); err != nil {
			failed++
			bridge.tracker.restore(sp)
			continue
		}
		closed++
	}
	audit.closedCount, audit.failedCount = closed, failed
	audit.reasonCode = rev.reason
	if failed > 0 {
		audit.outcome = string(permissionmodel.OutcomeDeny)
		raw, _ := json.Marshal(map[string]any{"closed": closed, "failed": failed})
		return proto.TextResult(string(raw), true)
	}
	audit.outcome = string(permissionmodel.OutcomeAllow)
	raw, _ := json.Marshal(map[string]any{"closed": closed, "failed": failed})
	return proto.TextResult(string(raw), false)
}

func reclaimTrackedSpace(ctx context.Context, sp trackedSpace, bridge Bridge) {
	if err := closeTrackedSpace(ctx, sp, bridge); err != nil {
		bridge.tracker.restore(sp)
		return
	}
	bridge.tracker.forget(sp.MachineID, sp.TaskSpace)
}

func closeTrackedSpace(ctx context.Context, sp trackedSpace, bridge Bridge) error {
	if bridge.backends == nil {
		return errors.New("agent browser backends are unavailable")
	}
	cleanupPolicy := sp.Policy
	cleanupPolicy.ReadOnly = false
	if err := ValidateSitePolicy(cleanupPolicy); err != nil {
		return err
	}
	var backend Backend
	for _, b := range bridge.backends() {
		if b != nil && b.Guarded() && strings.EqualFold(b.Name(), sp.Backend) {
			backend = b
			break
		}
	}
	if backend == nil {
		return errors.New("agent browser cleanup backend is unavailable")
	}
	out, err := backend.Run(ctx, sp.ExtID, sp.MachineID, sp.Slot, CloseTaskSpaceScript, CloseTaskSpaceTimeoutMS, cleanupPolicy)
	if err != nil {
		return err
	}
	if out.Error != "" {
		return errors.New("agent browser task space cleanup failed")
	}
	return nil
}
