// Package agentbrowser is the Hub policy bridge for read-only standalone coding Agent browser
// calls. It resolves authoritative owner policy, trigger provenance and inherited delegation
// ceilings from live Hub session state and delegates execution to the extension manager's guarded
// browser backend bridge.
//
//persona:layer library
package agentbrowser

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	extbrowser "github.com/nwverse/persona/server/internal/extmgr/agentbrowser"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/permissionmodel"
	"github.com/nwverse/persona/server/internal/proto"
)

// NodeMethod is the node to Hub request method for verified read-only agent browser calls.
const NodeMethod = "agent.browser.call"

// Aliases keep the root wiring free of a direct permissionmodel import.
type Policy = permissionmodel.Policy
type TriggerContext = permissionmodel.TriggerContext

const TriggerOwnerDirect = permissionmodel.TriggerOwnerDirect

var idRe = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// Bridge is the extension manager's guarded browser execution and revocation seam.
type Bridge interface {
	AgentBrowser(ctx context.Context, req extbrowser.Request) proto.ToolResult
	AgentBrowserRevoke(ctx context.Context, rev extbrowser.Revocation) proto.ToolResult
}

// Host supplies authoritative live state. None of these values come from the Agent.
type Host interface {
	Policy(ctx context.Context) Policy
	Trust(ctx context.Context, machine, sessionID string, ownerChannel ...bool) autonomy.TrustDecision
	Guest(ctx context.Context, machine, sessionID string) ([]string, bool, error)
	Session(machine, sessionID string) (proto.Session, bool)
	Bridge() (Bridge, bool)
}

type host struct {
	policy  func(ctx context.Context) Policy
	trust   func(ctx context.Context, machine, sessionID string, ownerChannel ...bool) autonomy.TrustDecision
	guest   func(ctx context.Context, machine, sessionID string) ([]string, bool, error)
	session func(machine, sessionID string) (proto.Session, bool)
	bridge  func() (Bridge, bool)
}

// NewHost builds the Hub policy bridge host from live session and settings callbacks.
func NewHost(policy func(ctx context.Context) Policy, trust func(ctx context.Context, machine, sessionID string, ownerChannel ...bool) autonomy.TrustDecision, guest func(ctx context.Context, machine, sessionID string) ([]string, bool, error), session func(machine, sessionID string) (proto.Session, bool), bridge func() (Bridge, bool)) Host {
	return host{policy: policy, trust: trust, guest: guest, session: session, bridge: bridge}
}

func (h host) Policy(ctx context.Context) Policy { return h.policy(ctx) }
func (h host) Trust(ctx context.Context, machine, sessionID string, ownerChannel ...bool) autonomy.TrustDecision {
	return h.trust(ctx, machine, sessionID, ownerChannel...)
}
func (h host) Guest(ctx context.Context, machine, sessionID string) ([]string, bool, error) {
	return h.guest(ctx, machine, sessionID)
}
func (h host) Session(machine, sessionID string) (proto.Session, bool) {
	return h.session(machine, sessionID)
}
func (h host) Bridge() (Bridge, bool) { return h.bridge() }

func triggerContext(ctx context.Context, machine string, host Host, session string) TriggerContext {
	return host.Trust(ctx, machine, session).TriggerContext(TriggerOwnerDirect)
}

type callParams struct {
	Action       string   `json:"action"`
	SessionID    string   `json:"session_id"`
	RuntimeID    string   `json:"runtime_id"`
	Machine      string   `json:"machine,omitempty"`
	Slot         string   `json:"slot,omitempty"`
	Full         bool     `json:"full,omitempty"`
	AllowedSites []string `json:"allowed_sites,omitempty"`
	Script       string   `json:"script,omitempty"`
	TimeoutMS    int      `json:"timeout_ms,omitempty"`
	Filename     string   `json:"filename,omitempty"`
	Reason       string   `json:"reason,omitempty"`
	TaskSpaces   []string `json:"task_spaces,omitempty"`
}

func deny(message string) proto.ToolResult { return proto.TextResult(message, true) }

func outcomeRank(o permissionmodel.Outcome) int {
	switch o {
	case permissionmodel.OutcomeAllow:
		return 0
	case permissionmodel.OutcomeAllowAudit:
		return 1
	case permissionmodel.OutcomeConfirm:
		return 2
	case permissionmodel.OutcomeIsolate:
		return 3
	case permissionmodel.OutcomeDeny:
		return 4
	default:
		return 5
	}
}

func inheritedCeiling(ctx context.Context, machine string, host Host, action, target string, policy permissionmodel.Policy, sess proto.Session) permissionmodel.Outcome {
	parent := strings.TrimSpace(sess.ParentSessionID)
	if parent == "" {
		return ""
	}
	visited := map[string]bool{sess.SessionID: true}
	var ceiling permissionmodel.Outcome
	for depth := 0; parent != "" && depth < 8; depth++ {
		if visited[parent] {
			return permissionmodel.OutcomeDeny
		}
		visited[parent] = true
		parentSess, ok := host.Session(machine, parent)
		if !ok {
			return permissionmodel.OutcomeDeny
		}
		if _, guest, err := host.Guest(ctx, machine, parent); err != nil || guest {
			return permissionmodel.OutcomeDeny
		}
		res := permissionmodel.EvaluateAgentBrowser(permissionmodel.EvalRequest{
			Trigger: triggerContext(ctx, machine, host, parent),
			Action:  action,
			Target:  target,
		}, policy, agentRegistry())
		if ceiling == "" || outcomeRank(res.EffectiveCeiling) > outcomeRank(ceiling) {
			ceiling = res.EffectiveCeiling
		}
		if ceiling == permissionmodel.OutcomeDeny {
			return ceiling
		}
		parent = strings.TrimSpace(parentSess.ParentSessionID)
	}
	if parent != "" {
		return permissionmodel.OutcomeDeny
	}
	return ceiling
}

// Handle decodes and validates one Hub agent browser request and runs it through the policy gate.
func Handle(ctx context.Context, callerMachine string, raw json.RawMessage, host Host) proto.ToolResult {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return deny("bad agent browser request")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	var p callParams
	if err := dec.Decode(&p); err != nil {
		return deny("bad agent browser request: " + err.Error())
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return deny("bad agent browser request: trailing data")
	}
	if !idRe.MatchString(callerMachine) {
		return deny("agent browser requires a verified runtime and session")
	}
	if p.Action == extbrowser.RevokeAction {
		if p.SessionID != "" && !idRe.MatchString(p.SessionID) {
			return deny("agent browser revocation requires a valid session")
		}
		if p.RuntimeID != "" && !idRe.MatchString(p.RuntimeID) {
			return deny("agent browser revocation requires a valid runtime")
		}
		if p.Reason == "" || !extbrowser.ValidRevocationReason(p.Reason) {
			return deny("agent browser revocation reason is invalid")
		}
		bridge, ok := host.Bridge()
		if !ok || bridge == nil {
			return deny("agent browser bridge is unavailable")
		}
		rev, err := extbrowser.NewRevocation(p.Reason, p.SessionID, p.Machine, slices.Clone(p.TaskSpaces))
		if err != nil {
			return deny(err.Error())
		}
		return bridge.AgentBrowserRevoke(ctx, rev)
	}
	if !idRe.MatchString(p.SessionID) || !idRe.MatchString(p.RuntimeID) {
		return deny("agent browser requires a verified runtime and session")
	}
	switch p.Action {
	case permissionmodel.AgentBrowserActionMachines, permissionmodel.AgentBrowserActionLook,
		permissionmodel.AgentBrowserActionRun, permissionmodel.AgentBrowserActionDownload:
	default:
		return deny("agent browser action is not available")
	}
	revokeClosed := func() {
		if bridge, found := host.Bridge(); found && bridge != nil {
			if rev, err := extbrowser.NewRevocation(extbrowser.RevokeReasonSessionClosed, p.SessionID, "", nil); err == nil {
				_ = bridge.AgentBrowserRevoke(ctx, rev)
			}
		}
	}
	sess, ok := host.Session(callerMachine, p.SessionID)
	if !ok {
		revokeClosed()
		return deny("agent browser tools are only available to standalone coding Agent sessions")
	}
	if sess.Assistant {
		return deny("agent browser tools are only available to standalone coding Agent sessions")
	}
	if sess.Archived {
		revokeClosed()
		return deny("agent browser tools are not available for closed sessions")
	}
	if _, guest, err := host.Guest(ctx, callerMachine, p.SessionID); err != nil || guest {
		return deny("agent browser tools are not available in guest sessions")
	}
	policy := host.Policy(ctx)
	if err := permissionmodel.ValidatePolicy(policy); err != nil {
		return deny("agent browser policy is unavailable")
	}
	trigger := triggerContext(ctx, callerMachine, host, p.SessionID)
	target := ""
	if p.Action == permissionmodel.AgentBrowserActionLook || strings.TrimSpace(p.Machine) != "" {
		target = strings.TrimSpace(p.Machine)
	}
	ceiling := inheritedCeiling(ctx, callerMachine, host, p.Action, target, policy, sess)
	bridge, ok := host.Bridge()
	if !ok || bridge == nil {
		return deny("agent browser bridge is unavailable")
	}
	req := extbrowser.NewRequest(p.Action, callerMachine, p.SessionID, p.RuntimeID, policy, trigger).
		WithTargetMachine(strings.TrimSpace(p.Machine)).
		WithSlot(strings.TrimSpace(p.Slot)).
		WithFull(p.Full).
		WithAllowedSites(slices.Clone(p.AllowedSites)).
		WithScript(p.Script).
		WithTimeoutMS(p.TimeoutMS).
		WithFilename(p.Filename).
		WithWorkspaceRoot(workspaceRoot(sess)).
		WithInheritedCeiling(ceiling)
	return bridge.AgentBrowser(ctx, req)
}

func workspaceRoot(sess proto.Session) string {
	if root := strings.TrimSpace(sess.WorkspaceCwd); root != "" {
		return root
	}
	return strings.TrimSpace(sess.Cwd)
}

var registryValue = sync.OnceValue(func() *permissionmodel.CapabilityRegistry {
	reg, err := permissionmodel.NewCapabilityRegistry()
	if err != nil {
		panic(err)
	}
	if err := permissionmodel.RegisterAgentBrowserCapabilities(reg); err != nil {
		panic(err)
	}
	return reg
})

func agentRegistry() *permissionmodel.CapabilityRegistry { return registryValue() }
