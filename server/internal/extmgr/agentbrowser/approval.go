package agentbrowser

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/browsersite"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/permissionmodel"
	"github.com/nwverse/persona/server/internal/proto"
)

// ApprovalFunc asks the owner through the hub approval-card path for one OutcomeConfirm call.
type ApprovalFunc func(ctx context.Context, req ApprovalRequest) (allowed bool, message string)

// ApprovalRequest is the structured owner approval card metadata. It never carries scripts, page
// content, cookies, passwords, OTPs or other secret values.
type ApprovalRequest struct {
	toolName      string
	summary       string
	input         json.RawMessage
	decisionClass proto.DecisionClass
	callerMachine string
	sessionID     string
	targetMachine string
	machineID     string
	machineName   string
	origins       []string
	action        string
	triggerSource string
	reasonCode    string
}

func (r ApprovalRequest) ToolName() string                   { return r.toolName }
func (r ApprovalRequest) Summary() string                    { return r.summary }
func (r ApprovalRequest) Input() json.RawMessage             { return slices.Clone(r.input) }
func (r ApprovalRequest) DecisionClass() proto.DecisionClass { return r.decisionClass }
func (r ApprovalRequest) CallerMachine() string              { return r.callerMachine }
func (r ApprovalRequest) SessionID() string                  { return r.sessionID }
func (r ApprovalRequest) TargetMachine() string              { return r.targetMachine }
func (r ApprovalRequest) MachineID() string                  { return r.machineID }
func (r ApprovalRequest) MachineName() string                { return r.machineName }
func (r ApprovalRequest) Origins() []string                  { return slices.Clone(r.origins) }
func (r ApprovalRequest) Action() string                     { return r.action }
func (r ApprovalRequest) TriggerSource() string              { return r.triggerSource }
func (r ApprovalRequest) ReasonCode() string                 { return r.reasonCode }

type policyRuntime struct {
	store       *PolicyStore
	lang        func() i18n.Lang
	machineInfo func(string) (string, string, string)
	approve     ApprovalFunc
}

// WithPolicy attaches the owner policy store, language source and machine info resolver.
func (b Bridge) WithPolicy(store *PolicyStore, lang func() i18n.Lang, machineInfo func(string) (string, string, string)) Bridge {
	if b.runtime == nil {
		b.runtime = &policyRuntime{}
	}
	b.runtime.store = store
	b.runtime.lang = lang
	b.runtime.machineInfo = machineInfo
	return b
}

// WithApproval attaches the owner approval-card callback used for OutcomeConfirm results.
func (b Bridge) WithApproval(fn ApprovalFunc) Bridge {
	if b.runtime == nil {
		b.runtime = &policyRuntime{}
	}
	b.runtime.approve = fn
	return b
}

func (b Bridge) policyStore() *PolicyStore {
	if b.runtime == nil {
		return nil
	}
	return b.runtime.store
}

func (b Bridge) language() i18n.Lang {
	if b.runtime != nil && b.runtime.lang != nil {
		if l := b.runtime.lang(); i18n.Valid(l) {
			return l
		}
	}
	return i18n.En
}

func (b Bridge) machine(id string) (mid, name, goos string) {
	if b.runtime != nil && b.runtime.machineInfo != nil && strings.TrimSpace(id) != "" {
		if gotID, gotName, gotOS := b.runtime.machineInfo(id); strings.TrimSpace(gotID) != "" {
			return gotID, gotName, gotOS
		}
	}
	return strings.TrimSpace(id), strings.TrimSpace(id), ""
}

func (b Bridge) gateRequestPolicy(req *Request) (string, string) {
	store := b.policyStore()
	if store == nil {
		return "", ""
	}
	st, err := store.snapshot()
	if err != nil {
		return "deny_policy_unavailable", "agent browser policy is unavailable"
	}
	if !st.Enabled {
		return "deny_policy_disabled", "agent browser policy is disabled"
	}
	effective, err := resolvePolicy(st)
	if err != nil {
		return "deny_policy_unavailable", "agent browser policy is unavailable"
	}
	req.policy = effective
	return "", ""
}

func (b Bridge) machinePolicyReason(machineID string) string {
	store := b.policyStore()
	if store == nil {
		return ""
	}
	ok, err := store.machineEnabled(machineID)
	if err != nil {
		return "deny_policy_unavailable"
	}
	if !ok {
		return "deny_machine_disabled"
	}
	return ""
}

func (b Bridge) machinePolicyAllowed(machineID string) bool {
	store := b.policyStore()
	if store == nil {
		return true
	}
	ok, err := store.machineEnabled(machineID)
	return err == nil && ok
}

func (b Bridge) originsPolicyReason(sites []string) string {
	store := b.policyStore()
	if store == nil {
		return ""
	}
	if err := store.originsAllowed(sites); err != nil {
		return "deny_site_allowlist"
	}
	return ""
}

func canonicalOrigins(sites []string) []string {
	if len(sites) == 0 {
		return []string{}
	}
	seen := make(map[string]bool, len(sites))
	out := make([]string, 0, len(sites))
	for _, raw := range sites {
		origin, err := browsersite.ParseOrigin(raw)
		if err != nil {
			continue
		}
		if !seen[origin] {
			seen[origin] = true
			out = append(out, origin)
		}
	}
	slices.Sort(out)
	return out
}

type approvalCardInput struct {
	Action        string   `json:"action"`
	TargetMachine string   `json:"target_machine"`
	MachineName   string   `json:"machine_name,omitempty"`
	Origins       []string `json:"origins"`
	CallerMachine string   `json:"caller_machine,omitempty"`
	SessionID     string   `json:"session_id"`
	TriggerSource string   `json:"trigger_source"`
	Provenance    string   `json:"provenance,omitempty"`
	ReasonCode    string   `json:"reason_code"`
	RunClass      string   `json:"run_class,omitempty"`
}

func buildApprovalRequest(req Request, res permissionmodel.EvalResult, bridge Bridge, action string, origins []string, decisionClass proto.DecisionClass, runClass string) ApprovalRequest {
	lang := bridge.language()
	mid, name, _ := bridge.machine(req.targetMachine)
	if mid == "" {
		mid = strings.TrimSpace(req.targetMachine)
	}
	display := name
	if display == "" {
		display = mid
	}
	origins = canonicalOrigins(origins)
	originText := strings.Join(origins, ", ")
	if len(origins) == 0 {
		originText = i18n.T(lang, "hub-browser.agent_no_origins")
	}
	source := string(req.trigger.Source)
	summary := i18n.T(lang, "hub-browser.agent_confirm", i18n.Args{
		"action": action, "machine": display, "origins": originText,
		"session": req.sessionID, "source": source,
	})
	tool, ok := permissionmodel.AgentBrowserToolForAction(action)
	if !ok {
		tool = strings.ReplaceAll(action, ".", "_")
	}
	input, _ := json.Marshal(approvalCardInput{
		Action: action, TargetMachine: mid, MachineName: name, Origins: origins,
		CallerMachine: req.callerMachine, SessionID: req.sessionID,
		TriggerSource: source, Provenance: string(req.trigger.Provenance),
		ReasonCode: string(res.ReasonCode), RunClass: runClass,
	})
	return ApprovalRequest{
		toolName: tool, summary: summary, input: input, decisionClass: decisionClass,
		callerMachine: req.callerMachine, sessionID: req.sessionID,
		targetMachine: req.targetMachine, machineID: mid, machineName: name,
		origins: origins, action: action, triggerSource: source, reasonCode: string(res.ReasonCode),
	}
}

type takeoverTarget struct {
	Kind         string `json:"kind"`
	ScreenLink   string `json:"screen_link,omitempty"`
	Instructions string `json:"instructions"`
}

type takeoverNotice struct {
	Outcome       string         `json:"outcome"`
	Action        string         `json:"action"`
	ReasonCode    string         `json:"reason_code"`
	TargetMachine string         `json:"target_machine"`
	MachineName   string         `json:"machine_name,omitempty"`
	MachineOS     string         `json:"machine_os,omitempty"`
	CallerMachine string         `json:"caller_machine,omitempty"`
	SessionID     string         `json:"session_id,omitempty"`
	TriggerSource string         `json:"trigger_source,omitempty"`
	Message       string         `json:"message"`
	Takeover      takeoverTarget `json:"takeover"`
}

func buildTakeoverNotice(req Request, res permissionmodel.EvalResult, bridge Bridge, action string) (takeoverNotice, string) {
	lang := bridge.language()
	mid, name, goos := bridge.machine(req.targetMachine)
	if mid == "" {
		mid = strings.TrimSpace(req.targetMachine)
	}
	if name == "" {
		name = mid
	}
	args := i18n.Args{"action": action, "machine": name, "reason": string(res.ReasonCode)}
	var key, kind, link string
	switch strings.ToLower(strings.TrimSpace(goos)) {
	case "linux":
		kind = "screen_link"
		link = "/screen/" + url.PathEscape(mid)
		args["screen"] = link
		key = "hub-browser.agent_takeover_linux"
	case "darwin", "macos":
		kind = "ego_lite_handoff"
		key = "hub-browser.agent_takeover_macos"
	case "windows":
		kind = "ego_lite_handoff"
		key = "hub-browser.agent_takeover_windows"
	default:
		kind = "owner_takeover"
		key = "hub-browser.agent_takeover_generic"
	}
	instructions := i18n.T(lang, key, args)
	notice := takeoverNotice{
		Outcome: string(permissionmodel.OutcomeIsolate), Action: action,
		ReasonCode: string(res.ReasonCode), TargetMachine: mid, MachineName: name,
		MachineOS: goos, CallerMachine: req.callerMachine, SessionID: req.sessionID,
		TriggerSource: string(req.trigger.Source), Message: instructions,
		Takeover: takeoverTarget{Kind: kind, ScreenLink: link, Instructions: instructions},
	}
	return notice, kind
}

func handleStructuredOutcome(ctx context.Context, req Request, res permissionmodel.EvalResult, bridge Bridge, action string, origins []string, decisionClass proto.DecisionClass, runClass string, audit *auditRecord) (proto.ToolResult, bool) {
	switch res.Outcome {
	case permissionmodel.OutcomeConfirm:
		if bridge.runtime == nil || bridge.runtime.approve == nil {
			revokeSessionSpacesOnDowngrade(ctx, req.sessionID, bridge)
			return proto.TextResult(outcomeFailureMessage(action, res), true), true
		}
		prompt := buildApprovalRequest(req, res, bridge, action, origins, decisionClass, runClass)
		allowed, message := bridge.runtime.approve(ctx, prompt)
		if allowed {
			audit.cardOutcome = "approved"
			if audit.outcome == string(permissionmodel.OutcomeConfirm) {
				audit.outcome = string(permissionmodel.OutcomeAllowAudit)
			}
			return proto.ToolResult{}, false
		}
		audit.cardOutcome = "declined"
		revokeSessionSpacesOnDowngrade(ctx, req.sessionID, bridge)
		if strings.TrimSpace(message) == "" {
			message = outcomeFailureMessage(action, res)
		}
		return proto.TextResult(message, true), true
	case permissionmodel.OutcomeIsolate:
		revokeSessionSpacesOnDowngrade(ctx, req.sessionID, bridge)
		notice, kind := buildTakeoverNotice(req, res, bridge, action)
		audit.takeoverKind = kind
		raw, err := json.Marshal(notice)
		if err != nil {
			return proto.TextResult(outcomeFailureMessage(action, res), true), true
		}
		return proto.TextResult(string(raw), true), true
	default:
		return proto.ToolResult{}, false
	}
}
