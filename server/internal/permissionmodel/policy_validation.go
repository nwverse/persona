package permissionmodel

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/permissionmodel/modelwire"
)

// PresetCustom is the wire projection value for a policy that matches none of the three presets.
const PresetCustom = modelwire.PresetCustom

// ValidatePolicy checks the closed sets, structural invariants and scope bounds of one 3+1 policy.
// It fails closed on any unknown enum value, negative cap, or high-risk confirmation disabled outside
// full access.
func ValidatePolicy(p Policy) error {
	if !p.Trigger.AutomationTier.Valid() {
		return fmt.Errorf("permissionmodel: invalid automation tier %q", p.Trigger.AutomationTier)
	}
	if !p.Trigger.ExternalTier.Valid() {
		return fmt.Errorf("permissionmodel: invalid external trigger tier %q", p.Trigger.ExternalTier)
	}
	seenRules := make(map[RuleID]bool, len(p.Trigger.AutomationRules))
	for _, rule := range p.Trigger.AutomationRules {
		if strings.TrimSpace(string(rule.ID)) == "" {
			return errors.New("permissionmodel: automation rule ID must not be empty")
		}
		if seenRules[rule.ID] {
			return fmt.Errorf("permissionmodel: duplicate automation rule ID %q", rule.ID)
		}
		seenRules[rule.ID] = true
		if strings.TrimSpace(rule.Source) == "" {
			return fmt.Errorf("permissionmodel: automation rule %q source must not be empty", rule.ID)
		}
		for _, action := range rule.AllowedActions {
			if strings.TrimSpace(action) == "" {
				return fmt.Errorf("permissionmodel: automation rule %q has an empty allowed action", rule.ID)
			}
		}
		for _, target := range rule.TargetAllowlist {
			if strings.TrimSpace(target) == "" {
				return fmt.Errorf("permissionmodel: automation rule %q has an empty target allowlist entry", rule.ID)
			}
		}
	}
	for _, action := range p.Trigger.ExternalAllowedActions {
		if strings.TrimSpace(action) == "" {
			return errors.New("permissionmodel: external allowed action must not be empty")
		}
	}
	if !p.Workspace.Tier.Valid() {
		return fmt.Errorf("permissionmodel: invalid workspace tier %q", p.Workspace.Tier)
	}
	if !p.Workspace.ConfirmHighRiskChanges && p.Workspace.Tier != WorkspaceFullAccess {
		return errors.New("permissionmodel: confirm_high_risk_changes may be off only under full_access")
	}
	personal := []struct {
		name string
		pol  PersonalDomainPolicy
	}{
		{"money_spending", p.Personal.MoneySpending},
		{"health_privacy", p.Personal.HealthPrivacy},
		{"speaking_as_owner", p.Personal.SpeakingAsOwner},
	}
	for _, item := range personal {
		if !item.pol.Tier.Valid() {
			return fmt.Errorf("permissionmodel: invalid personal tier %q for %s", item.pol.Tier, item.name)
		}
		if item.pol.Scope.PerTransactionCapCents < 0 || item.pol.Scope.DailyCapCents < 0 {
			return fmt.Errorf("permissionmodel: negative scope cap for %s", item.name)
		}
		for _, list := range [][]string{item.pol.Scope.AllowedMerchants, item.pol.Scope.AllowedChannels, item.pol.Scope.AllowedRecipients} {
			for _, entry := range list {
				if strings.TrimSpace(entry) == "" {
					return fmt.Errorf("permissionmodel: empty scope allowlist entry for %s", item.name)
				}
			}
		}
	}
	credentials := []struct {
		name string
		pol  CredentialDomainPolicy
	}{
		{"passwords_login", p.Credentials.PasswordsLogin},
		{"second_factor", p.Credentials.SecondFactor},
		{"device_physical_lock", p.Credentials.DevicePhysicalLock},
		{"policy_settings_mutation", p.Credentials.PolicySettingsMutation},
	}
	for _, item := range credentials {
		if !item.pol.Tier.Valid() {
			return fmt.Errorf("permissionmodel: invalid credential tier %q for %s", item.pol.Tier, item.name)
		}
		for _, target := range item.pol.AllowedVaultTargets {
			if strings.TrimSpace(target) == "" {
				return fmt.Errorf("permissionmodel: empty vault target for %s", item.name)
			}
		}
	}
	return nil
}

// MatchingPreset returns the preset profile equal to p, or PresetCustom when none matches.
func MatchingPreset(p Policy) PresetName {
	for _, name := range PresetNames() {
		preset, ok := Preset(name)
		if ok && EqualPolicy(p, preset) {
			return name
		}
	}
	return PresetCustom
}

// EqualPolicy reports whether two policies carry the same closed-set values and normalized lists.
// Nil and empty slices compare equal.
func EqualPolicy(a, b Policy) bool {
	if a.Trigger.AutomationTier != b.Trigger.AutomationTier || a.Trigger.ExternalTier != b.Trigger.ExternalTier ||
		!slices.Equal(a.Trigger.ExternalAllowedActions, b.Trigger.ExternalAllowedActions) ||
		len(a.Trigger.AutomationRules) != len(b.Trigger.AutomationRules) ||
		a.Workspace != b.Workspace {
		return false
	}
	for i := range a.Trigger.AutomationRules {
		x, y := a.Trigger.AutomationRules[i], b.Trigger.AutomationRules[i]
		if x.ID != y.ID || x.Source != y.Source || !slices.Equal(x.AllowedActions, y.AllowedActions) ||
			!slices.Equal(x.TargetAllowlist, y.TargetAllowlist) {
			return false
		}
	}
	if !equalPersonal(a.Personal.MoneySpending, b.Personal.MoneySpending) ||
		!equalPersonal(a.Personal.HealthPrivacy, b.Personal.HealthPrivacy) ||
		!equalPersonal(a.Personal.SpeakingAsOwner, b.Personal.SpeakingAsOwner) {
		return false
	}
	return equalCredential(a.Credentials.PasswordsLogin, b.Credentials.PasswordsLogin) &&
		equalCredential(a.Credentials.SecondFactor, b.Credentials.SecondFactor) &&
		equalCredential(a.Credentials.DevicePhysicalLock, b.Credentials.DevicePhysicalLock) &&
		equalCredential(a.Credentials.PolicySettingsMutation, b.Credentials.PolicySettingsMutation)
}

func equalPersonal(a, b PersonalDomainPolicy) bool {
	return a.Tier == b.Tier && a.Scope.PerTransactionCapCents == b.Scope.PerTransactionCapCents &&
		a.Scope.DailyCapCents == b.Scope.DailyCapCents &&
		slices.Equal(a.Scope.AllowedMerchants, b.Scope.AllowedMerchants) &&
		slices.Equal(a.Scope.AllowedChannels, b.Scope.AllowedChannels) &&
		slices.Equal(a.Scope.AllowedRecipients, b.Scope.AllowedRecipients)
}

func equalCredential(a, b CredentialDomainPolicy) bool {
	return a.Tier == b.Tier && slices.Equal(a.AllowedVaultTargets, b.AllowedVaultTargets)
}

// ClonePolicy returns a deep copy of p so callers can mutate blocks without sharing slices.
func ClonePolicy(p Policy) Policy {
	p.Trigger.AutomationRules = slices.Clone(p.Trigger.AutomationRules)
	for i := range p.Trigger.AutomationRules {
		p.Trigger.AutomationRules[i].AllowedActions = slices.Clone(p.Trigger.AutomationRules[i].AllowedActions)
		p.Trigger.AutomationRules[i].TargetAllowlist = slices.Clone(p.Trigger.AutomationRules[i].TargetAllowlist)
	}
	p.Trigger.ExternalAllowedActions = slices.Clone(p.Trigger.ExternalAllowedActions)
	p.Personal.MoneySpending.Scope.AllowedMerchants = slices.Clone(p.Personal.MoneySpending.Scope.AllowedMerchants)
	p.Personal.MoneySpending.Scope.AllowedChannels = slices.Clone(p.Personal.MoneySpending.Scope.AllowedChannels)
	p.Personal.MoneySpending.Scope.AllowedRecipients = slices.Clone(p.Personal.MoneySpending.Scope.AllowedRecipients)
	p.Personal.HealthPrivacy.Scope.AllowedMerchants = slices.Clone(p.Personal.HealthPrivacy.Scope.AllowedMerchants)
	p.Personal.HealthPrivacy.Scope.AllowedChannels = slices.Clone(p.Personal.HealthPrivacy.Scope.AllowedChannels)
	p.Personal.HealthPrivacy.Scope.AllowedRecipients = slices.Clone(p.Personal.HealthPrivacy.Scope.AllowedRecipients)
	p.Personal.SpeakingAsOwner.Scope.AllowedMerchants = slices.Clone(p.Personal.SpeakingAsOwner.Scope.AllowedMerchants)
	p.Personal.SpeakingAsOwner.Scope.AllowedChannels = slices.Clone(p.Personal.SpeakingAsOwner.Scope.AllowedChannels)
	p.Personal.SpeakingAsOwner.Scope.AllowedRecipients = slices.Clone(p.Personal.SpeakingAsOwner.Scope.AllowedRecipients)
	p.Credentials.PasswordsLogin.AllowedVaultTargets = slices.Clone(p.Credentials.PasswordsLogin.AllowedVaultTargets)
	p.Credentials.SecondFactor.AllowedVaultTargets = slices.Clone(p.Credentials.SecondFactor.AllowedVaultTargets)
	p.Credentials.DevicePhysicalLock.AllowedVaultTargets = slices.Clone(p.Credentials.DevicePhysicalLock.AllowedVaultTargets)
	p.Credentials.PolicySettingsMutation.AllowedVaultTargets = slices.Clone(p.Credentials.PolicySettingsMutation.AllowedVaultTargets)
	return p
}
