package taskcaps

import "slices"

// ModuleState is the default manager's live hello facts the module gates read: its connection state, capabilities
// and effective module features.
type ModuleState struct {
	Connected      bool
	Capabilities   []string
	ModuleFeatures []string
}

// Allowed evaluates a phone-tool policy against the hello. A policy without a module gate is always allowed.
func (s ModuleState) Allowed(policy PhoneToolPolicy) bool {
	if policy.Module == "" && policy.SwitchCapability == "" {
		return true
	}
	return ModuleSwitchAllowed(s.Connected, s.Capabilities, s.ModuleFeatures, policy.Module, policy.SwitchCapability)
}

// ModuleSwitchAllowed reports whether the live default manager announced the module's switch capability or its
// module.<id> flag. A missing hello (not connected) is never allowed: the phone-tool gates stay fail-closed.
func ModuleSwitchAllowed(connected bool, capabilities, moduleFeatures []string, moduleID, switchCapability string) bool {
	if !connected {
		return false
	}
	if switchCapability != "" && slices.Contains(capabilities, switchCapability) {
		return true
	}
	return moduleID != "" && slices.Contains(moduleFeatures, "module."+moduleID)
}
