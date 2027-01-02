package permissionmodel

import "errors"

// Canonical action names for standalone coding Agent browser calls (RFC #51834).
const (
	AgentBrowserActionMachines     = "agent.browser.machines"
	AgentBrowserActionLook         = "agent.browser.look"
	AgentBrowserActionNavigate     = "agent.browser.navigate"
	AgentBrowserActionRun          = "agent.browser.run"
	AgentBrowserActionDownload     = "agent.browser.download"
	AgentBrowserActionSecretFill   = "agent.browser.secret_fill"
	AgentBrowserActionCookieAccess = "agent.browser.cookie_access"
	AgentBrowserActionPolicyChange = "agent.browser.policy_change"
)

// MCP tool names exposed on the scoped standalone coding Agent browser surface. They map one-to-one
// onto the canonical actions; credential and cookie actions have no MCP tool name.
const (
	AgentBrowserToolMachines      = "agent_browser_machines"
	AgentBrowserToolLook          = "agent_browser_look"
	AgentBrowserToolRun           = "agent_browser_run"
	AgentBrowserToolFetchDownload = "agent_browser_fetch_download"
)

// AgentBrowserToolNames returns the MCP tool names exposed for standalone coding Agents.
func AgentBrowserToolNames() []string {
	return []string{AgentBrowserToolMachines, AgentBrowserToolLook, AgentBrowserToolRun, AgentBrowserToolFetchDownload}
}

// AgentBrowserActionForTool maps a scoped MCP tool name to its canonical permission action.
func AgentBrowserActionForTool(tool string) (string, bool) {
	switch tool {
	case AgentBrowserToolMachines:
		return AgentBrowserActionMachines, true
	case AgentBrowserToolLook:
		return AgentBrowserActionLook, true
	case AgentBrowserToolRun:
		return AgentBrowserActionRun, true
	case AgentBrowserToolFetchDownload:
		return AgentBrowserActionDownload, true
	}
	return "", false
}

// AgentBrowserToolForAction maps a canonical permission action to its scoped MCP tool name.
func AgentBrowserToolForAction(action string) (string, bool) {
	switch action {
	case AgentBrowserActionMachines:
		return AgentBrowserToolMachines, true
	case AgentBrowserActionLook:
		return AgentBrowserToolLook, true
	case AgentBrowserActionRun:
		return AgentBrowserToolRun, true
	case AgentBrowserActionDownload:
		return AgentBrowserToolFetchDownload, true
	}
	return "", false
}

// AgentBrowserActionNames returns the eight canonical agent.browser.* action names in RFC order.
// The returned slice is a fresh copy the caller may retain or mutate.
func AgentBrowserActionNames() []string {
	return []string{
		AgentBrowserActionMachines,
		AgentBrowserActionLook,
		AgentBrowserActionNavigate,
		AgentBrowserActionRun,
		AgentBrowserActionDownload,
		AgentBrowserActionSecretFill,
		AgentBrowserActionCookieAccess,
		AgentBrowserActionPolicyChange,
	}
}

// AgentBrowserDescriptors returns the canonical capability descriptors for the eight
// agent.browser.* actions. Every call returns fresh descriptors, so mutating the result does not
// affect later calls or registrations.
//
// The descriptors are classified conservatively:
//   - navigate and run carry the outward side effect because arbitrary page interaction can submit
//     forms or call fetch() under the owner's session; only look is classified as read.
//   - run is registered with its base speaking_as_owner sub-domain. A caller whose domain
//     classifier also identifies money_spending, health_privacy, or credentials_sovereignty
//     composes an explicit compound descriptor with those additional sub-domains (and track
//     credentials_sovereignty when passwords_login is added); Evaluate takes the strictest
//     touched track across the compound action.
//   - cookie_access and policy_change are registered for defense-in-depth and are denied by
//     EvaluateAgentBrowser for every standalone Agent trigger.
func AgentBrowserDescriptors() []ActionDescriptor {
	return []ActionDescriptor{
		{
			Name:       AgentBrowserActionMachines,
			Tracks:     []CapabilityTrack{TrackWorkspaceDevice},
			SideEffect: SideEffectRead,
			TargetKind: TargetKindGeneric,
		},
		{
			Name:       AgentBrowserActionLook,
			Tracks:     []CapabilityTrack{TrackWorkspaceDevice},
			SideEffect: SideEffectRead,
			TargetKind: TargetKindGeneric,
		},
		{
			Name:       AgentBrowserActionNavigate,
			Tracks:     []CapabilityTrack{TrackWorkspaceDevice, TrackOutwardPersonal},
			SubDomains: []SubDomain{SubSpeakingAsOwner},
			SideEffect: SideEffectOutward,
			TargetKind: TargetKindGeneric,
		},
		{
			Name:       AgentBrowserActionRun,
			Tracks:     []CapabilityTrack{TrackWorkspaceDevice, TrackOutwardPersonal},
			SubDomains: []SubDomain{SubSpeakingAsOwner},
			SideEffect: SideEffectOutward,
			TargetKind: TargetKindGeneric,
		},
		{
			Name:       AgentBrowserActionDownload,
			Tracks:     []CapabilityTrack{TrackWorkspaceDevice},
			SideEffect: SideEffectWrite,
			TargetKind: TargetKindWorkspacePath,
		},
		{
			Name:       AgentBrowserActionSecretFill,
			Tracks:     []CapabilityTrack{TrackWorkspaceDevice, TrackCredentialsSovereignty},
			SubDomains: []SubDomain{SubPasswordsLogin},
			SideEffect: SideEffectCredential,
			TargetKind: TargetKindCredential,
		},
		{
			Name:       AgentBrowserActionCookieAccess,
			Tracks:     []CapabilityTrack{TrackCredentialsSovereignty},
			SubDomains: []SubDomain{SubPasswordsLogin},
			SideEffect: SideEffectCredential,
			TargetKind: TargetKindCredential,
		},
		{
			Name:       AgentBrowserActionPolicyChange,
			Tracks:     []CapabilityTrack{TrackCredentialsSovereignty},
			SubDomains: []SubDomain{SubPolicySettingsMutation},
			SideEffect: SideEffectPolicyMutation,
			TargetKind: TargetKindSettings,
		},
	}
}

// RegisterAgentBrowserCapabilities validates and registers all eight canonical agent.browser.*
// descriptors in r. It fails without registering a partial set when r is nil or a descriptor is
// invalid.
func RegisterAgentBrowserCapabilities(r *CapabilityRegistry) error {
	if r == nil {
		return errors.New("permissionmodel: nil capability registry")
	}
	descriptors := AgentBrowserDescriptors()
	for _, d := range descriptors {
		if err := ValidateActionDescriptor(d); err != nil {
			return err
		}
	}
	for _, d := range descriptors {
		if err := r.Register(d); err != nil {
			return err
		}
	}
	return nil
}

func isAgentBrowserAction(name string) bool {
	switch name {
	case AgentBrowserActionMachines, AgentBrowserActionLook, AgentBrowserActionNavigate,
		AgentBrowserActionRun, AgentBrowserActionDownload, AgentBrowserActionSecretFill,
		AgentBrowserActionCookieAccess, AgentBrowserActionPolicyChange:
		return true
	}
	return false
}

func isAgentBrowserBlockedAction(name string) bool {
	switch name {
	case AgentBrowserActionCookieAccess, AgentBrowserActionPolicyChange:
		return true
	}
	return false
}

// AgentBrowserRunDescriptor composes the capability descriptor for one agent.browser.run execution.
// A script classified read-only keeps only the workspace/device read track and is evaluated as a read;
// a mutating script keeps the canonical outward speaking_as_owner descriptor. Detected compound
// sub-domains add their tracks and raise the side effect to the strictest touched class.
func AgentBrowserRunDescriptor(readOnly bool, extra ...SubDomain) (ActionDescriptor, error) {
	desc := ActionDescriptor{
		Name:       AgentBrowserActionRun,
		Tracks:     []CapabilityTrack{TrackWorkspaceDevice, TrackOutwardPersonal},
		SubDomains: []SubDomain{SubSpeakingAsOwner},
		SideEffect: SideEffectOutward,
		TargetKind: TargetKindGeneric,
	}
	if readOnly && len(extra) == 0 {
		desc.Tracks = []CapabilityTrack{TrackWorkspaceDevice}
		desc.SubDomains = nil
		desc.SideEffect = SideEffectRead
	}
	for _, sub := range extra {
		switch sub {
		case SubMoneySpending, SubHealthPrivacy:
			desc.SubDomains = append(desc.SubDomains, sub)
		case SubPasswordsLogin:
			desc.Tracks = append(desc.Tracks, TrackCredentialsSovereignty)
			desc.SubDomains = append(desc.SubDomains, sub)
			desc.SideEffect = SideEffectCredential
		default:
			return ActionDescriptor{}, errors.New("permissionmodel: unsupported agent.browser.run compound sub-domain")
		}
	}
	if err := ValidateActionDescriptor(desc); err != nil {
		return ActionDescriptor{}, err
	}
	return desc, nil
}

// EvaluateAgentBrowser evaluates one browser call made by a standalone coding Agent (RFC #51834).
// It fails closed on the browser surface itself before delegating to Evaluate:
//   - an action outside AgentBrowserActionNames is denied with ReasonDenyAgentBrowserUnregistered,
//     even if a broader registry contains it;
//   - cookie_access and policy_change are always denied with ReasonDenyAgentBrowserBlocked and
//     RequiresAudit, regardless of trigger source, preset, or inherited ceiling.
//
// Every other canonical action is evaluated by Evaluate unchanged. EvaluateAgentBrowser is pure
// and performs no I/O.
func EvaluateAgentBrowser(req EvalRequest, policy Policy, registry *CapabilityRegistry) EvalResult {
	if !isAgentBrowserAction(req.Action) {
		return earlyDeny(ReasonDenyAgentBrowserUnregistered, "")
	}
	if isAgentBrowserBlockedAction(req.Action) {
		return earlyDeny(ReasonDenyAgentBrowserBlocked, TrackCredentialsSovereignty)
	}
	return Evaluate(req, policy, registry)
}
