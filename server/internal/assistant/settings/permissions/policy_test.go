package permissions

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/permissionmodel"
	"github.com/nwverse/persona/server/internal/permissionmodel/modelwire"
)

func ptr[T any](v T) *T { return &v }

func TestParsePermissionPolicyPatchStrict(t *testing.T) {
	for _, raw := range []string{
		`{}`, `null`, `   `, `{"preset":null}`, `{"workspace":null}`, `{"workspace":{"tier":"auto_edit"},"trigger":null}`,
		`{"workspace":{"tier":null}}`, `{"workspace":{"tier":"auto_edit","confirm_high_risk_changes":null}}`,
		`{"trigger":{"automation_rules":[{"id":"r1","source":"webhook","allowed_actions":["read",null]}]}}`,
		`{"personal":{"money_spending":{"scope":{"allowed_merchants":["shop.example",null]}}}}`,
		`{"preset":123}`, `{"preset":"custom"}`, `{"preset":"unknown"}`,
		`{"preset":"strict_control","workspace":{"tier":"auto_edit"}}`, `{"workspace":{"unknown":true}}`, `{"workspace":{"tier":"nope"}}`,
		`{"workspace":{}}`, `{"trigger":{}}`, `{"personal":{}}`, `{"credentials":{}}`,
		`{"personal":{"money_spending":{}}}`, `{"personal":{"money_spending":{"scope":{}}}}`,
		`{"credentials":{"passwords_login":{}}}`, `{"trigger":{"automation_tier":"draft"},"workspace":{}}`,
		`{"workspace":{"tier":"auto_edit"}} trailing`, `{"workspace":{"tier":"auto_edit"}}{}`, `[]`, `"strict_control"`,
	} {
		if _, err := parsePermissionPolicyPatch(json.RawMessage(raw)); err == nil {
			t.Errorf("raw %s: expected strict parse error", raw)
		}
	}
	for _, raw := range []string{`{"preset":"strict_control"}`, `{"preset":"developer_velocity"}`, `{"preset":"full_custody"}`, `{"workspace":{"tier":"auto_edit"}}`, `{"trigger":{"automation_tier":"draft"},"credentials":{"second_factor":{"tier":"disabled"}}}`} {
		if _, err := parsePermissionPolicyPatch(json.RawMessage(raw)); err != nil {
			t.Errorf("raw %s: unexpected error %v", raw, err)
		}
	}
}

func TestResolvePermissionPolicyPresetAndBlocks(t *testing.T) {
	for _, name := range permissionmodel.PresetNames() {
		raw, _ := json.Marshal(map[string]string{"preset": string(name)})
		patch, err := parsePermissionPolicyPatch(raw)
		if err != nil {
			t.Fatal(err)
		}
		got, err := resolvePermissionPolicy(*patch, permissionmodel.DefaultPolicy())
		if err != nil {
			t.Fatalf("preset %s: %v", name, err)
		}
		want, _ := permissionmodel.Preset(name)
		if !permissionmodel.EqualPolicy(got, want) || permissionmodel.MatchingPreset(got) != name {
			t.Fatalf("preset %s resolved to %+v, want %+v", name, got, want)
		}
	}

	current := permissionmodel.DeveloperVelocityPreset()
	patch, err := parsePermissionPolicyPatch(json.RawMessage(`{"workspace":{"tier":"auto_edit"},"personal":{"money_spending":{"tier":"auto_within_scope","scope":{"per_transaction_cap_cents":500,"daily_cap_cents":1000,"allowed_merchants":["shop.example"]}}},"credentials":{"passwords_login":{"tier":"managed_vault_auto_fill","allowed_vault_targets":["vault://login/*"]}}}`))
	if err != nil {
		t.Fatal(err)
	}
	got, err := resolvePermissionPolicy(*patch, current)
	if err != nil {
		t.Fatal(err)
	}
	if got.Workspace.Tier != modelwire.WorkspaceAutoEdit || got.Personal.MoneySpending.Tier != modelwire.PersonalAutoWithinScope ||
		got.Personal.MoneySpending.Scope.PerTransactionCapCents != 500 || got.Credentials.PasswordsLogin.Tier != modelwire.CredentialManagedVaultAutoFill {
		t.Fatalf("block write = %+v", got)
	}
	if got.Personal.HealthPrivacy.Tier != modelwire.PersonalAskEveryTime || !got.Workspace.ConfirmHighRiskChanges {
		t.Fatalf("untouched blocks changed: %+v", got)
	}

	// Structural invariants fail closed.
	for _, raw := range []string{
		`{"workspace":{"tier":"auto_edit","confirm_high_risk_changes":false}}`,
		`{"personal":{"money_spending":{"scope":{"per_transaction_cap_cents":-1}}}}`,
		`{"trigger":{"automation_rules":[{"id":"","source":"webhook"}]}}`,
		`{"credentials":{"passwords_login":{"tier":"unknown"}}}`,
	} {
		p, err := parsePermissionPolicyPatch(json.RawMessage(raw))
		if err != nil {
			continue
		}
		if _, err := resolvePermissionPolicy(*p, current); err == nil {
			t.Errorf("raw %s: expected validation error", raw)
		}
	}
}

func TestPermissionPolicyEscalationRequiresExplicitConfirmation(t *testing.T) {
	base := permissionmodel.DefaultPolicy()
	strict, _ := permissionmodel.Preset(modelwire.PresetStrictControl)
	dev, _ := permissionmodel.Preset(modelwire.PresetDeveloperVelocity)
	custody, _ := permissionmodel.Preset(modelwire.PresetFullCustody)

	// Legacy mixed state migrates to ask every time; the safe preset needs no confirmation.
	legacyProjection, migration := ProjectLegacyState("bypassPermissions", "bypassPermissions", "guided", nil, nil)
	if legacyProjection.Policy.Workspace.Tier != modelwire.WorkspaceAskEveryTime || !migration.LegacyMixed || !migration.ReconciliationRequired ||
		migration.Source != modelwire.MigrationSourceLegacyMixed {
		t.Fatalf("legacy mixed projection = %+v %+v", legacyProjection, migration)
	}
	strictRaw := json.RawMessage(`{"preset":"strict_control"}`)
	if next, code, err := ValidatePermissionPolicyHTTP(strictRaw, nil, legacyProjection.Policy); err != nil || code != "" {
		t.Fatalf("strict control write from legacy mixed = %+v code=%q err=%v", next, code, err)
	}

	// Any wider preset or block requires confirmation and fails with the stable code otherwise.
	for _, raw := range []json.RawMessage{
		json.RawMessage(`{"preset":"developer_velocity"}`),
		json.RawMessage(`{"preset":"full_custody"}`),
		json.RawMessage(`{"workspace":{"tier":"full_access"}}`),
		json.RawMessage(`{"personal":{"speaking_as_owner":{"tier":"full_delegation"}}}`),
		json.RawMessage(`{"credentials":{"policy_settings_mutation":{"tier":"managed_vault_auto_fill"}}}`),
		json.RawMessage(`{"trigger":{"automation_tier":"rule_allowlist","automation_rules":[{"id":"r1","source":"webhook","allowed_actions":["read"]}]}}`),
	} {
		if _, code, err := ValidatePermissionPolicyHTTP(raw, nil, base); err == nil || code != CodePermissionPolicyConfirmRequired {
			t.Fatalf("raw %s: code=%q err=%v, want %s", raw, code, err, CodePermissionPolicyConfirmRequired)
		}
		if _, code, err := ValidatePermissionPolicyHTTP(raw, ptr(false), base); err == nil || code != CodePermissionPolicyConfirmRequired {
			t.Fatalf("raw %s confirm=false: code=%q err=%v", raw, code, err)
		}
		if _, code, err := ValidatePermissionPolicyHTTP(raw, ptr(true), base); err != nil || code != "" {
			t.Fatalf("raw %s confirm=true: code=%q err=%v", raw, code, err)
		}
	}

	// Downgrades from wider authority need no confirmation and are not escalations.
	for _, tc := range []struct {
		current, next modelwire.Policy
	}{
		{dev, strict},
		{custody, dev},
		{custody, strict},
		{base, strict},
	} {
		if PermissionPolicyEscalates(tc.current, tc.next) {
			t.Fatalf("downgrade %+v -> %+v reported as escalation", tc.current.Workspace.Tier, tc.next.Workspace.Tier)
		}
	}
	if !PermissionPolicyEscalates(base, dev) || !PermissionPolicyEscalates(dev, custody) {
		t.Fatal("preset escalation not detected")
	}
	if !PermissionPolicyEscalates(strict, base) {
		// Strict control external is ignore and automation draft; default allows read-only draft automation.
		t.Fatal("strict control to default automation/external widening not detected")
	}

	// Widening an auto-within-scope allowlist requires confirmation; narrowing does not.
	scoped := base
	scoped.Personal.MoneySpending = modelwire.PersonalDomainPolicy{Tier: modelwire.PersonalAutoWithinScope,
		Scope: modelwire.ScopeLimits{PerTransactionCapCents: 500, DailyCapCents: 1000, AllowedMerchants: []string{"shop.example"}}}
	wider := scoped
	wider.Personal.MoneySpending.Scope.AllowedMerchants = []string{"shop.example", "other.example"}
	if !PermissionPolicyEscalates(scoped, wider) || PermissionPolicyEscalates(wider, scoped) {
		t.Fatal("scope allowlist widening/narrowing misclassified")
	}
}

func TestSettingsCanonicalPersistenceAndLegacyRollingSync(t *testing.T) {
	var watch *bool
	var s Settings
	dev, _ := permissionmodel.Preset(modelwire.PresetDeveloperVelocity)
	s.SetPermissionPolicy(dev, &watch)
	projection, migration := s.PolicyProjection(watch)
	if projection.Preset != modelwire.PresetDeveloperVelocity || migration.Source != modelwire.MigrationSourceExplicitPolicy ||
		migration.ReconciliationRequired || s.SavedTier() != "bypassPermissions" ||
		s.DefaultMode() != "bypassPermissions" || s.SavedPolicy() != OrchestrationAutonomous ||
		s.SavedReversible() == nil || !*s.SavedReversible() || watch == nil || !*watch {
		t.Fatalf("canonical persistence = %+v %+v tier=%q mode=%q policy=%q reversible=%v watch=%v", projection, migration, s.SavedTier(), s.DefaultMode(), s.SavedPolicy(), s.SavedReversible(), watch)
	}

	// A legacy client downgrading permission_tier keeps the canonical workspace block aligned and strict.
	if err := s.Patch(ptr("default"), nil, nil, false, &watch); err != nil {
		t.Fatal(err)
	}
	projection, migration = s.PolicyProjection(watch)
	if projection.Policy.Workspace.Tier != modelwire.WorkspaceAskEveryTime || !projection.Policy.Workspace.ConfirmHighRiskChanges ||
		projection.Preset == modelwire.PresetDeveloperVelocity || migration.Source != modelwire.MigrationSourceExplicitPolicy {
		t.Fatalf("legacy downgrade projection = %+v %+v", projection, migration)
	}

	// A legacy client re-escalating to full access through default_permission_mode requires confirmation and keeps
	// the canonical policy aligned once confirmed.
	if err := s.Patch(nil, nil, ptr("bypassPermissions"), false, &watch); !errors.Is(err, ErrConfirmRequired) {
		t.Fatalf("unconfirmed legacy full access = %v, want ErrConfirmRequired", err)
	}
	if err := s.Patch(nil, nil, ptr("bypassPermissions"), true, &watch); err != nil {
		t.Fatal(err)
	}
	projection, _ = s.PolicyProjection(watch)
	if projection.Policy.Workspace.Tier != modelwire.WorkspaceFullAccess || !projection.Policy.Workspace.ConfirmHighRiskChanges {
		t.Fatalf("legacy confirmed full access projection = %+v", projection)
	}

	// Invalid stored canonical policy falls back to safe legacy migration and flags reconciliation.
	bad := modelwire.Policy{Workspace: modelwire.WorkspacePolicy{Tier: "bogus"}}
	fallback, badMigration := ProjectStoredPolicy(&bad, "bypassPermissions", "bypassPermissions", "guided", nil, nil)
	if fallback.Policy.Workspace.Tier != modelwire.WorkspaceAskEveryTime || badMigration.Source != modelwire.MigrationSourceInvalidStoredPolicy ||
		!badMigration.ReconciliationRequired {
		t.Fatalf("invalid stored policy fallback = %+v %+v", fallback, badMigration)
	}
}

func policyPatchJSON(p modelwire.Policy) json.RawMessage {
	list := func(values []string) []string {
		if values == nil {
			return []string{}
		}
		return values
	}
	rule := func(r modelwire.AutomationRuleSpec) map[string]any {
		return map[string]any{"id": r.ID, "source": r.Source, "allowed_actions": list(r.AllowedActions), "target_allowlist": list(r.TargetAllowlist)}
	}
	rules := make([]map[string]any, 0, len(p.Trigger.AutomationRules))
	for _, r := range p.Trigger.AutomationRules {
		rules = append(rules, rule(r))
	}
	scope := func(s modelwire.ScopeLimits) map[string]any {
		return map[string]any{"per_transaction_cap_cents": s.PerTransactionCapCents, "daily_cap_cents": s.DailyCapCents,
			"allowed_merchants": list(s.AllowedMerchants), "allowed_channels": list(s.AllowedChannels), "allowed_recipients": list(s.AllowedRecipients)}
	}
	personal := func(d modelwire.PersonalDomainPolicy) map[string]any {
		return map[string]any{"tier": d.Tier, "scope": scope(d.Scope)}
	}
	credential := func(d modelwire.CredentialDomainPolicy) map[string]any {
		return map[string]any{"tier": d.Tier, "allowed_vault_targets": list(d.AllowedVaultTargets)}
	}
	raw, err := json.Marshal(map[string]any{
		"trigger": map[string]any{"automation_tier": p.Trigger.AutomationTier, "external_tier": p.Trigger.ExternalTier,
			"automation_rules": rules, "external_allowed_actions": list(p.Trigger.ExternalAllowedActions)},
		"workspace": map[string]any{"tier": p.Workspace.Tier, "confirm_high_risk_changes": p.Workspace.ConfirmHighRiskChanges},
		"personal": map[string]any{"money_spending": personal(p.Personal.MoneySpending),
			"health_privacy": personal(p.Personal.HealthPrivacy), "speaking_as_owner": personal(p.Personal.SpeakingAsOwner)},
		"credentials": map[string]any{"passwords_login": credential(p.Credentials.PasswordsLogin),
			"second_factor": credential(p.Credentials.SecondFactor), "device_physical_lock": credential(p.Credentials.DevicePhysicalLock),
			"policy_settings_mutation": credential(p.Credentials.PolicySettingsMutation)},
	})
	if err != nil {
		panic(err)
	}
	return raw
}

func genPolicy(t *rapid.T, label string) modelwire.Policy {
	workspaceTier := rapid.SampledFrom([]modelwire.WorkspaceTier{modelwire.WorkspaceAskEveryTime, modelwire.WorkspaceAutoEdit, modelwire.WorkspaceFullAccess}).Draw(t, label+"_workspace")
	confirm := true
	if workspaceTier == modelwire.WorkspaceFullAccess {
		confirm = rapid.Bool().Draw(t, label+"_confirm")
	}
	ruleCount := rapid.IntRange(0, 2).Draw(t, label+"_rule_count")
	rules := make([]modelwire.AutomationRuleSpec, 0, ruleCount)
	actions := []string{"read", "write"}
	for i := range ruleCount {
		ruleActions := rapid.SliceOfNDistinct(rapid.SampledFrom(actions), 0, len(actions), func(s string) string { return s }).Draw(t, label+"_rule_actions")
		targets := rapid.SliceOfNDistinct(rapid.SampledFrom([]string{"repo/*", "repo/example"}), 0, 2, func(s string) string { return s }).Draw(t, label+"_rule_targets")
		rules = append(rules, modelwire.AutomationRuleSpec{ID: modelwire.RuleID("r" + string(rune('1'+i))), Source: "webhook", AllowedActions: ruleActions, TargetAllowlist: targets})
	}
	externalActions := rapid.SliceOfNDistinct(rapid.SampledFrom([]string{"read", "send"}), 0, 2, func(s string) string { return s }).Draw(t, label+"_external_actions")
	personalTier := func(name string) modelwire.PersonalDomainPolicy {
		tier := rapid.SampledFrom([]modelwire.PersonalTier{modelwire.PersonalDisabled, modelwire.PersonalAskEveryTime, modelwire.PersonalAutoWithinScope, modelwire.PersonalFullDelegation}).Draw(t, label+"_"+name)
		if tier != modelwire.PersonalAutoWithinScope {
			return modelwire.PersonalDomainPolicy{Tier: tier}
		}
		return modelwire.PersonalDomainPolicy{Tier: tier, Scope: modelwire.ScopeLimits{
			PerTransactionCapCents: int64(rapid.IntRange(0, 5000).Draw(t, label+"_"+name+"_ptx")),
			DailyCapCents:          int64(rapid.IntRange(0, 10000).Draw(t, label+"_"+name+"_daily")),
			AllowedMerchants:       rapid.SliceOfNDistinct(rapid.SampledFrom([]string{"shop.example", "other.example"}), 0, 2, func(s string) string { return s }).Draw(t, label+"_"+name+"_merchants"),
			AllowedChannels:        rapid.SliceOfNDistinct(rapid.SampledFrom([]string{"web.example", "mail.example"}), 0, 2, func(s string) string { return s }).Draw(t, label+"_"+name+"_channels"),
			AllowedRecipients:      rapid.SliceOfNDistinct(rapid.SampledFrom([]string{"me@example.com", "team@example.com"}), 0, 2, func(s string) string { return s }).Draw(t, label+"_"+name+"_recipients"),
		}}
	}
	credential := func(name string) modelwire.CredentialDomainPolicy {
		tier := rapid.SampledFrom([]modelwire.CredentialTier{modelwire.CredentialDisabled, modelwire.CredentialOwnerIsolatedOnly, modelwire.CredentialManagedVaultAutoFill, modelwire.CredentialFullDelegation}).Draw(t, label+"_"+name)
		targets := rapid.SliceOfNDistinct(rapid.SampledFrom([]string{"vault://login/*", "vault://bank/*"}), 0, 2, func(s string) string { return s }).Draw(t, label+"_"+name+"_vaults")
		return modelwire.CredentialDomainPolicy{Tier: tier, AllowedVaultTargets: targets}
	}
	p := modelwire.Policy{
		Trigger: modelwire.TriggerPolicy{
			AutomationTier:         rapid.SampledFrom([]modelwire.AutomationTier{modelwire.AutomationDraft, modelwire.AutomationRuleAllowlist, modelwire.AutomationFullDelegation}).Draw(t, label+"_automation"),
			ExternalTier:           rapid.SampledFrom([]modelwire.ExternalTriggerTier{modelwire.ExternalIgnore, modelwire.ExternalReadOnlyDraft, modelwire.ExternalAllowlisted, modelwire.ExternalFullDelegation}).Draw(t, label+"_external"),
			AutomationRules:        rules,
			ExternalAllowedActions: externalActions,
		},
		Workspace:   modelwire.WorkspacePolicy{Tier: workspaceTier, ConfirmHighRiskChanges: confirm},
		Personal:    modelwire.PersonalPolicies{MoneySpending: personalTier("money"), HealthPrivacy: personalTier("health"), SpeakingAsOwner: personalTier("speaking")},
		Credentials: modelwire.CredentialPolicies{PasswordsLogin: credential("passwords"), SecondFactor: credential("second_factor"), DevicePhysicalLock: credential("device_lock"), PolicySettingsMutation: credential("policy_mutation")},
	}
	if err := permissionmodel.ValidatePolicy(p); err != nil {
		t.Fatalf("generated invalid policy: %v\n%+v", err, p)
	}
	return p
}

func TestRapidPolicyProjectionAndEscalation(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		current := genPolicy(t, "current")
		next := genPolicy(t, "next")
		raw := policyPatchJSON(next)
		got, code, err := ValidatePermissionPolicyHTTP(raw, ptr(true), current)
		if err != nil || code != "" {
			t.Fatalf("confirmed block write failed: %v\ncurrent=%+v\nnext=%+v", err, current, next)
		}
		if !permissionmodel.EqualPolicy(got, next) {
			t.Fatalf("resolved block write drifted from next policy:\ngot=%+v\nnext=%+v", got, next)
		}
		escalates := PermissionPolicyEscalates(current, next)
		_, rejectCode, rejectErr := ValidatePermissionPolicyHTTP(raw, nil, current)
		if escalates {
			if rejectErr == nil || rejectCode != CodePermissionPolicyConfirmRequired {
				t.Fatalf("escalating write accepted without confirmation: code=%q err=%v\ncurrent=%+v\nnext=%+v", rejectCode, rejectErr, current, next)
			}
		} else if rejectErr != nil || rejectCode != "" {
			t.Fatalf("non-escalating write rejected: code=%q err=%v\ncurrent=%+v\nnext=%+v", rejectCode, rejectErr, current, next)
		}
		// Canonical persistence projects the policy back losslessly and marks it explicit.
		var watch *bool
		var s Settings
		s.SetPermissionPolicy(next, &watch)
		projection, migration := s.PolicyProjection(watch)
		if !permissionmodel.EqualPolicy(projection.Policy, next) || migration.Source != modelwire.MigrationSourceExplicitPolicy || migration.ReconciliationRequired {
			t.Fatalf("stored policy did not round-trip: %+v %+v", projection, migration)
		}
	})
}

func TestParsePermissionPolicyPatchAcceptsEmptyScopeWithTier(t *testing.T) {
	for _, raw := range []string{
		`{"personal":{"money_spending":{"tier":"ask_every_time","scope":{}}}}`,
		`{"personal":{"health_privacy":{"tier":"disabled","scope":{}}}}`,
		`{"personal":{"speaking_as_owner":{"tier":"full_delegation","scope":{}}}}`,
	} {
		if _, err := parsePermissionPolicyPatch(json.RawMessage(raw)); err != nil {
			t.Errorf("raw %s: unexpected error %v", raw, err)
		}
	}
	// An empty scope object without a tier is still a bare no-op patch and fails closed.
	for _, raw := range []string{
		`{"personal":{"money_spending":{"scope":{}}}}`,
		`{"personal":{"health_privacy":{"tier":null,"scope":{}}}}`,
	} {
		if _, err := parsePermissionPolicyPatch(json.RawMessage(raw)); err == nil {
			t.Errorf("raw %s: expected strict parse error", raw)
		}
	}
}

func customScopedPolicy() modelwire.Policy {
	p := permissionmodel.DeveloperVelocityPreset()
	p.Trigger.AutomationRules = []modelwire.AutomationRuleSpec{{
		ID: "r1", Source: "webhook", AllowedActions: []string{"read"}, TargetAllowlist: []string{"repo/*"},
	}}
	p.Trigger.ExternalAllowedActions = []string{"send"}
	p.Personal.MoneySpending = modelwire.PersonalDomainPolicy{Tier: modelwire.PersonalAutoWithinScope,
		Scope: modelwire.ScopeLimits{
			PerTransactionCapCents: 500, DailyCapCents: 1000,
			AllowedMerchants: []string{"shop.example", "grocer.*"}, AllowedRecipients: []string{"me@example.com"},
		}}
	p.Personal.HealthPrivacy = modelwire.PersonalDomainPolicy{Tier: modelwire.PersonalAutoWithinScope,
		Scope: modelwire.ScopeLimits{AllowedChannels: []string{"clinic.example"}, AllowedRecipients: []string{"me@example.com"}}}
	p.Personal.SpeakingAsOwner = modelwire.PersonalDomainPolicy{Tier: modelwire.PersonalAutoWithinScope,
		Scope: modelwire.ScopeLimits{AllowedChannels: []string{"chat.example"}}}
	p.Credentials.PasswordsLogin = modelwire.CredentialDomainPolicy{Tier: modelwire.CredentialManagedVaultAutoFill,
		AllowedVaultTargets: []string{"vault://login/*"}}
	return p
}

func customEmptyScopePolicy() modelwire.Policy {
	p := permissionmodel.DefaultPolicy()
	p.Personal.MoneySpending = modelwire.PersonalDomainPolicy{Tier: modelwire.PersonalAutoWithinScope}
	p.Personal.HealthPrivacy = modelwire.PersonalDomainPolicy{Tier: modelwire.PersonalDisabled}
	p.Personal.SpeakingAsOwner = modelwire.PersonalDomainPolicy{Tier: modelwire.PersonalFullDelegation}
	return p
}

// staleDestinationPolicy carries stale scope limits, rules, external actions and vault targets that a
// complete policy document write must replace instead of leaking into the written policy.
func staleDestinationPolicy() modelwire.Policy {
	p := customScopedPolicy()
	p.Trigger.AutomationRules = []modelwire.AutomationRuleSpec{{
		ID: "stale", Source: "schedule", AllowedActions: []string{"write"}, TargetAllowlist: []string{"repo/stale"},
	}}
	p.Trigger.ExternalAllowedActions = []string{"write"}
	p.Personal.MoneySpending.Scope.AllowedChannels = []string{"stale.example"}
	p.Personal.SpeakingAsOwner.Scope.AllowedRecipients = []string{"stale@example.com"}
	p.Credentials.PasswordsLogin.AllowedVaultTargets = []string{"vault://stale/*"}
	return p
}

func roundTripPolicies(t *testing.T) []struct {
	name   string
	policy modelwire.Policy
	preset modelwire.PresetName
} {
	strict, _ := permissionmodel.Preset(modelwire.PresetStrictControl)
	dev, _ := permissionmodel.Preset(modelwire.PresetDeveloperVelocity)
	custody, _ := permissionmodel.Preset(modelwire.PresetFullCustody)
	scoped := customScopedPolicy()
	empty := customEmptyScopePolicy()
	return []struct {
		name   string
		policy modelwire.Policy
		preset modelwire.PresetName
	}{
		{"strict_control", strict, modelwire.PresetStrictControl},
		{"developer_velocity", dev, modelwire.PresetDeveloperVelocity},
		{"full_custody", custody, modelwire.PresetFullCustody},
		{"custom_scoped", scoped, modelwire.PresetCustom},
		{"custom_empty_scope", empty, modelwire.PresetCustom},
	}
}

func TestPermissionPolicyFullDocumentRoundTrip(t *testing.T) {
	stale := staleDestinationPolicy()
	if err := permissionmodel.ValidatePolicy(stale); err != nil {
		t.Fatalf("stale destination policy invalid: %v", err)
	}
	for _, tc := range roundTripPolicies(t) {
		raw, err := json.Marshal(tc.policy)
		if err != nil {
			t.Fatal(err)
		}
		patch, err := parsePermissionPolicyPatch(raw)
		if err != nil {
			t.Fatalf("%s: full document rejected: %v\n%s", tc.name, err, raw)
		}
		got, err := resolvePermissionPolicy(*patch, stale)
		if err != nil {
			t.Fatalf("%s: resolve over stale policy: %v", tc.name, err)
		}
		if !permissionmodel.EqualPolicy(got, tc.policy) {
			t.Fatalf("%s: full document write leaked stale state:\ngot=%+v\nwant=%+v", tc.name, got, tc.policy)
		}
		httpNext, code, err := ValidatePermissionPolicyHTTP(raw, ptr(true), stale)
		if err != nil || code != "" {
			t.Fatalf("%s: HTTP full document write failed: code=%q err=%v", tc.name, code, err)
		}
		if !permissionmodel.EqualPolicy(httpNext, tc.policy) {
			t.Fatalf("%s: HTTP full document write drifted: %+v", tc.name, httpNext)
		}
		if gotPreset := permissionmodel.MatchingPreset(got); gotPreset != tc.preset {
			t.Fatalf("%s: projected preset %q, want %q", tc.name, gotPreset, tc.preset)
		}
	}
	// Presets serialize an empty scope object, which is the exact full-document roundtrip shape.
	strict, _ := permissionmodel.Preset(modelwire.PresetStrictControl)
	strictRaw, _ := json.Marshal(strict)
	if !strings.Contains(string(strictRaw), `"scope":{}`) {
		t.Fatalf("strict control document lacks empty scope object: %s", strictRaw)
	}
	// Switching a tier with an explicit empty scope clears any stale scope limits.
	current := customScopedPolicy()
	switchPatch, err := parsePermissionPolicyPatch(json.RawMessage(`{"personal":{"money_spending":{"tier":"ask_every_time","scope":{}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	switched, err := resolvePermissionPolicy(*switchPatch, current)
	if err != nil {
		t.Fatal(err)
	}
	if switched.Personal.MoneySpending.Tier != modelwire.PersonalAskEveryTime ||
		len(switched.Personal.MoneySpending.Scope.AllowedMerchants) != 0 ||
		switched.Personal.MoneySpending.Scope.PerTransactionCapCents != 0 ||
		switched.Personal.MoneySpending.Scope.DailyCapCents != 0 ||
		!reflect.DeepEqual(switched.Personal.HealthPrivacy, current.Personal.HealthPrivacy) {
		t.Fatalf("tier switch with empty scope = %+v", switched.Personal)
	}
}

func TestPermissionPolicyClearingAllowlistRequiresConfirmation(t *testing.T) {
	base := permissionmodel.DefaultPolicy()
	base.Personal.SpeakingAsOwner = modelwire.PersonalDomainPolicy{Tier: modelwire.PersonalAutoWithinScope,
		Scope: modelwire.ScopeLimits{AllowedChannels: []string{"chat.example"}, AllowedRecipients: []string{"me@example.com"}}}
	clearRecipients := json.RawMessage(`{"personal":{"speaking_as_owner":{"scope":{"allowed_recipients":[]}}}}`)
	next, code, err := ValidatePermissionPolicyHTTP(clearRecipients, ptr(true), base)
	if err != nil || code != "" {
		t.Fatalf("confirmed clear recipients failed: code=%q err=%v", code, err)
	}
	if len(next.Personal.SpeakingAsOwner.Scope.AllowedChannels) != 1 || len(next.Personal.SpeakingAsOwner.Scope.AllowedRecipients) != 0 {
		t.Fatalf("clear recipients result = %+v", next.Personal.SpeakingAsOwner)
	}
	if !PermissionPolicyEscalates(base, next) {
		t.Fatal("clearing allowed_recipients while keeping allowed_channels not classified as escalation")
	}
	if _, code, err := ValidatePermissionPolicyHTTP(clearRecipients, nil, base); err == nil || code != CodePermissionPolicyConfirmRequired {
		t.Fatalf("unconfirmed clear recipients: code=%q err=%v, want %s", code, err, CodePermissionPolicyConfirmRequired)
	}
	registry, err := permissionmodel.NewCapabilityRegistry(modelwire.ActionDescriptor{
		Name: "send_as_owner", Tracks: []modelwire.CapabilityTrack{modelwire.TrackOutwardPersonal},
		SubDomains: []modelwire.SubDomain{modelwire.SubSpeakingAsOwner},
		SideEffect: modelwire.SideEffectOutward, TargetKind: modelwire.TargetKindMessage,
	})
	if err != nil {
		t.Fatal(err)
	}
	req := modelwire.EvalRequest{
		Trigger: modelwire.TriggerContext{Source: modelwire.TriggerOwnerDirect},
		Action:  "send_as_owner", Channel: "chat.example",
	}
	before := permissionmodel.Evaluate(req, base, registry)
	after := permissionmodel.Evaluate(req, next, registry)
	if before.Outcome != modelwire.OutcomeConfirm || after.Outcome != modelwire.OutcomeAllowAudit {
		t.Fatalf("evaluate widening = before %+v after %+v", before, after)
	}

	// Clearing allowed_channels while keeping allowed_recipients is the symmetric widening.
	clearChannels := json.RawMessage(`{"personal":{"speaking_as_owner":{"scope":{"allowed_channels":[]}}}}`)
	if _, code, err := ValidatePermissionPolicyHTTP(clearChannels, nil, base); err == nil || code != CodePermissionPolicyConfirmRequired {
		t.Fatalf("unconfirmed clear channels: code=%q err=%v", code, err)
	}

	// Money spending clearing recipients while keeping merchants also widens.
	money := permissionmodel.DefaultPolicy()
	money.Personal.MoneySpending = modelwire.PersonalDomainPolicy{Tier: modelwire.PersonalAutoWithinScope,
		Scope: modelwire.ScopeLimits{PerTransactionCapCents: 500, DailyCapCents: 1000,
			AllowedMerchants: []string{"shop.example"}, AllowedRecipients: []string{"me@example.com"}}}
	clearMoneyRecipients := json.RawMessage(`{"personal":{"money_spending":{"scope":{"allowed_recipients":[]}}}}`)
	if _, code, err := ValidatePermissionPolicyHTTP(clearMoneyRecipients, nil, money); err == nil || code != CodePermissionPolicyConfirmRequired {
		t.Fatalf("unconfirmed clear money recipients: code=%q err=%v", code, err)
	}
	// Clearing every allowlist stays fail-closed and does not widen authority.
	clearedAll, err := resolvePermissionPolicy(permissionPolicyPatch{Personal: &personalPoliciesPatch{
		SpeakingAsOwner: &personalDomainPolicyPatch{Scope: &scopeLimitsPatch{
			AllowedChannels: ptr([]string{}), AllowedRecipients: ptr([]string{}),
		}},
	}}, base)
	if err != nil {
		t.Fatal(err)
	}
	if len(clearedAll.Personal.SpeakingAsOwner.Scope.AllowedChannels) != 0 ||
		len(clearedAll.Personal.SpeakingAsOwner.Scope.AllowedRecipients) != 0 ||
		PermissionPolicyEscalates(base, clearedAll) {
		t.Fatalf("clearing all allowlists = %+v escalates=%v", clearedAll.Personal.SpeakingAsOwner, PermissionPolicyEscalates(base, clearedAll))
	}
}

func TestPermissionPolicyCapClearingWidening(t *testing.T) {
	base := permissionmodel.DefaultPolicy()
	// One positive and one zero cap rejects every target; clearing both to zero accepts zero-amount targets.
	base.Personal.MoneySpending = modelwire.PersonalDomainPolicy{Tier: modelwire.PersonalAutoWithinScope,
		Scope: modelwire.ScopeLimits{PerTransactionCapCents: 100, DailyCapCents: 0, AllowedMerchants: []string{"shop.example"}}}
	clearCaps := json.RawMessage(`{"personal":{"money_spending":{"scope":{"per_transaction_cap_cents":0,"daily_cap_cents":0}}}}`)
	next, code, err := ValidatePermissionPolicyHTTP(clearCaps, ptr(true), base)
	if err != nil || code != "" {
		t.Fatalf("confirmed cap clear failed: code=%q err=%v", code, err)
	}
	if !PermissionPolicyEscalates(base, next) {
		t.Fatal("clearing mixed caps not classified as escalation")
	}
	if _, code, err := ValidatePermissionPolicyHTTP(clearCaps, nil, base); err == nil || code != CodePermissionPolicyConfirmRequired {
		t.Fatalf("unconfirmed cap clear: code=%q err=%v, want %s", code, err, CodePermissionPolicyConfirmRequired)
	}
	registry, err := permissionmodel.NewCapabilityRegistry(modelwire.ActionDescriptor{
		Name: "spend", Tracks: []modelwire.CapabilityTrack{modelwire.TrackOutwardPersonal},
		SubDomains: []modelwire.SubDomain{modelwire.SubMoneySpending},
		SideEffect: modelwire.SideEffectMoney, TargetKind: modelwire.TargetKindPayment,
	})
	if err != nil {
		t.Fatal(err)
	}
	req := modelwire.EvalRequest{
		Trigger: modelwire.TriggerContext{Source: modelwire.TriggerOwnerDirect},
		Action:  "spend", Merchant: "shop.example",
	}
	before := permissionmodel.Evaluate(req, base, registry)
	after := permissionmodel.Evaluate(req, next, registry)
	if before.Outcome != modelwire.OutcomeConfirm || after.Outcome != modelwire.OutcomeAllowAudit {
		t.Fatalf("cap clear evaluate widening = before %+v after %+v", before, after)
	}

	// Clearing two positive caps to zero only removes the cap guard for zero-amount targets, which
	// the positive caps already accepted; positive amounts become stricter, so it is not escalation.
	positive := base
	positive.Personal.MoneySpending.Scope.PerTransactionCapCents = 500
	positive.Personal.MoneySpending.Scope.DailyCapCents = 1000
	cleared, err := resolvePermissionPolicy(permissionPolicyPatch{Personal: &personalPoliciesPatch{
		MoneySpending: &personalDomainPolicyPatch{Scope: &scopeLimitsPatch{
			PerTransactionCapCents: ptr(int64(0)), DailyCapCents: ptr(int64(0)),
		}},
	}}, positive)
	if err != nil {
		t.Fatal(err)
	}
	if PermissionPolicyEscalates(positive, cleared) {
		t.Fatal("clearing two positive caps to zero misclassified as escalation")
	}
	for _, req := range []modelwire.EvalRequest{
		{Trigger: modelwire.TriggerContext{Source: modelwire.TriggerOwnerDirect}, Action: "spend", Merchant: "shop.example"},
		{Trigger: modelwire.TriggerContext{Source: modelwire.TriggerOwnerDirect}, Action: "spend", Merchant: "shop.example", AmountCents: 100, DailySpentCents: 0},
		{Trigger: modelwire.TriggerContext{Source: modelwire.TriggerOwnerDirect}, Action: "spend", Merchant: "shop.example", AmountCents: 600, DailySpentCents: 0},
	} {
		before := permissionmodel.Evaluate(req, positive, registry)
		after := permissionmodel.Evaluate(req, cleared, registry)
		if testOutcomeRank(after.Outcome) < testOutcomeRank(before.Outcome) {
			t.Fatalf("cap clear loosened %+v: before %+v after %+v", req, before, after)
		}
	}
}

func testOutcomeRank(o modelwire.Outcome) int {
	switch o {
	case modelwire.OutcomeAllow:
		return 0
	case modelwire.OutcomeAllowAudit:
		return 1
	case modelwire.OutcomeConfirm:
		return 2
	case modelwire.OutcomeIsolate:
		return 3
	case modelwire.OutcomeDeny:
		return 4
	default:
		return 5
	}
}

func genPolicyList(t *rapid.T, label string, options []string) []string {
	return rapid.SliceOfNDistinct(rapid.SampledFrom(options), 0, len(options), func(s string) string { return s }).Draw(t, label)
}

func mutatePersonalPolicy(policy *modelwire.Policy, sub modelwire.OutwardSubDomain, mutate func(*modelwire.PersonalDomainPolicy)) {
	switch sub {
	case modelwire.OutwardMoneySpending:
		mutate(&policy.Personal.MoneySpending)
	case modelwire.OutwardHealthPrivacy:
		mutate(&policy.Personal.HealthPrivacy)
	case modelwire.OutwardSpeakingAsOwner:
		mutate(&policy.Personal.SpeakingAsOwner)
	}
}

func genNextPolicy(t *rapid.T, current modelwire.Policy) modelwire.Policy {
	next := permissionmodel.ClonePolicy(current)
	personalSub := func() modelwire.OutwardSubDomain {
		return rapid.SampledFrom([]modelwire.OutwardSubDomain{
			modelwire.OutwardMoneySpending, modelwire.OutwardHealthPrivacy, modelwire.OutwardSpeakingAsOwner,
		}).Draw(t, "mutate_personal_sub")
	}
	switch rapid.IntRange(0, 7).Draw(t, "mutation") {
	case 0:
		sub := personalSub()
		tier := rapid.SampledFrom([]modelwire.PersonalTier{
			modelwire.PersonalDisabled, modelwire.PersonalAskEveryTime,
			modelwire.PersonalAutoWithinScope, modelwire.PersonalFullDelegation,
		}).Draw(t, "mutate_personal_tier")
		mutatePersonalPolicy(&next, sub, func(d *modelwire.PersonalDomainPolicy) { d.Tier = tier })
	case 1:
		sub := personalSub()
		per := rapid.SampledFrom([]int64{0, 0, 50, 100, 500}).Draw(t, "mutate_per_cap")
		daily := rapid.SampledFrom([]int64{0, 0, 100, 500, 1000}).Draw(t, "mutate_daily_cap")
		mutatePersonalPolicy(&next, sub, func(d *modelwire.PersonalDomainPolicy) {
			d.Scope.PerTransactionCapCents = per
			d.Scope.DailyCapCents = daily
		})
	case 2:
		sub := personalSub()
		options := []string{"shop.example", "grocer.*", "*", "clinic.example", "web.example", "me@example.com", "team@example.com"}
		list := genPolicyList(t, "mutate_allowlist", options)
		switch rapid.IntRange(0, 2).Draw(t, "mutate_allowlist_dim") {
		case 0:
			mutatePersonalPolicy(&next, sub, func(d *modelwire.PersonalDomainPolicy) { d.Scope.AllowedMerchants = list })
		case 1:
			mutatePersonalPolicy(&next, sub, func(d *modelwire.PersonalDomainPolicy) { d.Scope.AllowedChannels = list })
		default:
			mutatePersonalPolicy(&next, sub, func(d *modelwire.PersonalDomainPolicy) { d.Scope.AllowedRecipients = list })
		}
	case 3:
		sub := rapid.SampledFrom([]modelwire.CredentialSubDomain{
			modelwire.CredentialPasswordsLogin, modelwire.CredentialSecondFactor,
			modelwire.CredentialDevicePhysicalLock, modelwire.CredentialPolicySettingsMutation,
		}).Draw(t, "mutate_credential_sub")
		tier := rapid.SampledFrom([]modelwire.CredentialTier{
			modelwire.CredentialDisabled, modelwire.CredentialOwnerIsolatedOnly,
			modelwire.CredentialManagedVaultAutoFill, modelwire.CredentialFullDelegation,
		}).Draw(t, "mutate_credential_tier")
		targets := genPolicyList(t, "mutate_vault_targets", []string{"vault://login/*", "vault://bank/*", "other", "*"})
		mutate := func(d *modelwire.CredentialDomainPolicy) {
			d.Tier = tier
			d.AllowedVaultTargets = targets
		}
		switch sub {
		case modelwire.CredentialPasswordsLogin:
			mutate(&next.Credentials.PasswordsLogin)
		case modelwire.CredentialSecondFactor:
			mutate(&next.Credentials.SecondFactor)
		case modelwire.CredentialDevicePhysicalLock:
			mutate(&next.Credentials.DevicePhysicalLock)
		default:
			mutate(&next.Credentials.PolicySettingsMutation)
		}
	case 4:
		next.Trigger.AutomationTier = rapid.SampledFrom([]modelwire.AutomationTier{
			modelwire.AutomationDraft, modelwire.AutomationRuleAllowlist, modelwire.AutomationFullDelegation,
		}).Draw(t, "mutate_automation_tier")
		ruleCount := rapid.IntRange(0, 2).Draw(t, "mutate_rule_count")
		rules := make([]modelwire.AutomationRuleSpec, 0, ruleCount)
		for i := range ruleCount {
			rules = append(rules, modelwire.AutomationRuleSpec{
				ID:              modelwire.RuleID("r" + string(rune('1'+i))),
				Source:          rapid.SampledFrom([]string{"webhook", "schedule", "*"}).Draw(t, "mutate_rule_source"),
				AllowedActions:  genPolicyList(t, "mutate_rule_actions", []string{"read", "write"}),
				TargetAllowlist: genPolicyList(t, "mutate_rule_targets", []string{"repo/*", "repo/example"}),
			})
		}
		next.Trigger.AutomationRules = rules
	case 5:
		next.Trigger.ExternalTier = rapid.SampledFrom([]modelwire.ExternalTriggerTier{
			modelwire.ExternalIgnore, modelwire.ExternalReadOnlyDraft,
			modelwire.ExternalAllowlisted, modelwire.ExternalFullDelegation,
		}).Draw(t, "mutate_external_tier")
		next.Trigger.ExternalAllowedActions = genPolicyList(t, "mutate_external_actions", []string{"read", "send", "write", "*"})
	case 6:
		tier := rapid.SampledFrom([]modelwire.WorkspaceTier{
			modelwire.WorkspaceAskEveryTime, modelwire.WorkspaceAutoEdit, modelwire.WorkspaceFullAccess,
		}).Draw(t, "mutate_workspace_tier")
		confirm := true
		if tier == modelwire.WorkspaceFullAccess {
			confirm = rapid.Bool().Draw(t, "mutate_workspace_confirm")
		}
		next.Workspace = modelwire.WorkspacePolicy{Tier: tier, ConfirmHighRiskChanges: confirm}
	default:
		next = genPolicy(t, "next")
	}
	return next
}

func TestRapidPermissionPolicyEscalationMonotone(t *testing.T) {
	descriptors := []modelwire.ActionDescriptor{
		{Name: "read", Tracks: []modelwire.CapabilityTrack{modelwire.TrackWorkspaceDevice}, SideEffect: modelwire.SideEffectRead, TargetKind: modelwire.TargetKindRepository},
		{Name: "write", Tracks: []modelwire.CapabilityTrack{modelwire.TrackWorkspaceDevice}, SideEffect: modelwire.SideEffectWrite, TargetKind: modelwire.TargetKindWorkspacePath},
		{Name: "high_risk", Tracks: []modelwire.CapabilityTrack{modelwire.TrackWorkspaceDevice}, SideEffect: modelwire.SideEffectHighRisk, HighRiskKind: modelwire.HighRiskForcePush, TargetKind: modelwire.TargetKindRepository},
		{Name: "money", Tracks: []modelwire.CapabilityTrack{modelwire.TrackOutwardPersonal}, SubDomains: []modelwire.SubDomain{modelwire.SubMoneySpending}, SideEffect: modelwire.SideEffectMoney, TargetKind: modelwire.TargetKindPayment},
		{Name: "health", Tracks: []modelwire.CapabilityTrack{modelwire.TrackOutwardPersonal}, SubDomains: []modelwire.SubDomain{modelwire.SubHealthPrivacy}, SideEffect: modelwire.SideEffectOutward, TargetKind: modelwire.TargetKindMessage},
		{Name: "speaking", Tracks: []modelwire.CapabilityTrack{modelwire.TrackOutwardPersonal}, SubDomains: []modelwire.SubDomain{modelwire.SubSpeakingAsOwner}, SideEffect: modelwire.SideEffectOutward, TargetKind: modelwire.TargetKindMessage},
		{Name: "passwords", Tracks: []modelwire.CapabilityTrack{modelwire.TrackCredentialsSovereignty}, SubDomains: []modelwire.SubDomain{modelwire.SubPasswordsLogin}, SideEffect: modelwire.SideEffectCredential, TargetKind: modelwire.TargetKindCredential},
		{Name: "second_factor", Tracks: []modelwire.CapabilityTrack{modelwire.TrackCredentialsSovereignty}, SubDomains: []modelwire.SubDomain{modelwire.SubSecondFactor}, SideEffect: modelwire.SideEffectCredential, TargetKind: modelwire.TargetKindCredential},
		{Name: "device_lock", Tracks: []modelwire.CapabilityTrack{modelwire.TrackCredentialsSovereignty}, SubDomains: []modelwire.SubDomain{modelwire.SubDevicePhysicalLock}, SideEffect: modelwire.SideEffectCredential, TargetKind: modelwire.TargetKindCredential},
		{Name: "policy_mutation", Tracks: []modelwire.CapabilityTrack{modelwire.TrackCredentialsSovereignty}, SubDomains: []modelwire.SubDomain{modelwire.SubPolicySettingsMutation}, SideEffect: modelwire.SideEffectPolicyMutation, TargetKind: modelwire.TargetKindSettings},
		{Name: "compound", Tracks: []modelwire.CapabilityTrack{modelwire.TrackWorkspaceDevice, modelwire.TrackOutwardPersonal, modelwire.TrackCredentialsSovereignty},
			SubDomains: []modelwire.SubDomain{modelwire.SubMoneySpending, modelwire.SubSpeakingAsOwner, modelwire.SubPasswordsLogin},
			SideEffect: modelwire.SideEffectHighRisk, TargetKind: modelwire.TargetKindGeneric},
	}
	registry, err := permissionmodel.NewCapabilityRegistry(descriptors...)
	if err != nil {
		t.Fatal(err)
	}
	actions := make([]string, 0, len(descriptors))
	for _, d := range descriptors {
		actions = append(actions, d.Name)
	}
	rapid.Check(t, func(t *rapid.T) {
		current := genPolicy(t, "current")
		next := genNextPolicy(t, current)
		if err := permissionmodel.ValidatePolicy(next); err != nil {
			t.Fatalf("generated invalid next policy: %v\n%+v", err, next)
		}
		escalates := PermissionPolicyEscalates(current, next)
		target := rapid.SampledFrom([]string{"", "repo/example", "repo/other", "vault://login/example", "vault://bank/example", "other"}).Draw(t, "target")
		merchant := rapid.SampledFrom([]string{"", "shop.example", "grocer.example", "evil.example"}).Draw(t, "merchant")
		channel := rapid.SampledFrom([]string{"", "clinic.example", "web.example", "chat.example"}).Draw(t, "channel")
		recipient := rapid.SampledFrom([]string{"", "me@example.com", "team@example.com", "other@example.com"}).Draw(t, "recipient")
		amount := int64(rapid.IntRange(-10, 2000).Draw(t, "amount"))
		dailySpent := int64(rapid.IntRange(-10, 5000).Draw(t, "daily_spent"))
		for _, action := range actions {
			req := modelwire.EvalRequest{
				Trigger:         modelwire.TriggerContext{Source: modelwire.TriggerOwnerDirect},
				Action:          action,
				Target:          target,
				Merchant:        merchant,
				Channel:         channel,
				Recipient:       recipient,
				AmountCents:     amount,
				DailySpentCents: dailySpent,
			}
			curRes := permissionmodel.Evaluate(req, current, registry)
			nextRes := permissionmodel.Evaluate(req, next, registry)
			if escalates {
				continue
			}
			if testOutcomeRank(nextRes.Outcome) < testOutcomeRank(curRes.Outcome) {
				t.Fatalf("non-escalating policy change produced a more permissive outcome:\ncurrent=%+v\nnext=%+v\nreq=%+v\ncurrentResult=%+v\nnextResult=%+v",
					current, next, req, curRes, nextRes)
			}
		}
	})
}

func TestRapidLegacyMigrationZeroSilentEscalation(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		tier := rapid.SampledFrom([]string{"", "default", "acceptEdits", "auto", "bypassPermissions", "plan", "guided", "model_led", "autonomous", "unknown"}).Draw(t, "tier")
		mode := rapid.SampledFrom([]string{"", "default", "acceptEdits", "auto", "plan", "bypassPermissions", "weird"}).Draw(t, "mode")
		policy := rapid.SampledFrom([]string{"", "guided", "autonomous", "model_led", "weird"}).Draw(t, "policy")
		reversible := rapid.SampledFrom([]*bool{nil, ptr(false), ptr(true)}).Draw(t, "reversible")
		snapshot := modelwire.LegacySnapshot{PermissionTier: tier, DefaultPermissionMode: mode, OrchestrationPolicy: policy}
		if reversible != nil {
			if *reversible {
				snapshot.AutoReversible = modelwire.OptionalBoolTrue
			} else {
				snapshot.AutoReversible = modelwire.OptionalBoolFalse
			}
		}
		result := permissionmodel.MigrateLegacy(snapshot)
		projection, migration := ProjectLegacyState(tier, mode, policy, reversible, nil)
		if err := permissionmodel.ValidatePolicy(projection.Policy); err != nil {
			t.Fatalf("migrated policy invalid: %v", err)
		}
		if !permissionmodel.EqualPolicy(projection.Policy, result.Policy) {
			t.Fatalf("projection drifted from canonical migration mapper:\ngot=%+v\nwant=%+v", projection.Policy, result.Policy)
		}
		if projection.Preset != permissionmodel.MatchingPreset(result.Policy) {
			t.Fatalf("preset %q does not match policy", projection.Preset)
		}
		p := projection.Policy
		if p.Personal.MoneySpending.Tier != modelwire.PersonalAskEveryTime || p.Personal.HealthPrivacy.Tier != modelwire.PersonalAskEveryTime ||
			p.Personal.SpeakingAsOwner.Tier != modelwire.PersonalAskEveryTime ||
			p.Credentials.PasswordsLogin.Tier != modelwire.CredentialOwnerIsolatedOnly || p.Credentials.SecondFactor.Tier != modelwire.CredentialOwnerIsolatedOnly ||
			p.Credentials.DevicePhysicalLock.Tier != modelwire.CredentialOwnerIsolatedOnly || p.Credentials.PolicySettingsMutation.Tier != modelwire.CredentialOwnerIsolatedOnly ||
			p.Trigger.ExternalTier != modelwire.ExternalReadOnlyDraft || p.Trigger.AutomationTier == modelwire.AutomationFullDelegation ||
			!p.Workspace.ConfirmHighRiskChanges || len(p.Trigger.AutomationRules) != 0 || len(p.Trigger.ExternalAllowedActions) != 0 {
			t.Fatalf("legacy migration escalated authority: %+v", p)
		}
		if result.LegacyMixed && !migration.LegacyMixed {
			t.Fatal("legacy mixed flag lost in projection")
		}
		if migration.LegacyMixed && !migration.ReconciliationRequired {
			t.Fatal("legacy mixed projection must require reconciliation")
		}
		if migration.Source != modelwire.MigrationSourceLegacyMigration && migration.Source != modelwire.MigrationSourceLegacyMixed {
			t.Fatalf("unexpected migration source %q", migration.Source)
		}
		if strings.Contains(strings.ToLower(strings.Join(migration.Warnings, " ")), "full_delegation") && p.Trigger.AutomationTier == modelwire.AutomationFullDelegation {
			t.Fatal("migration warning contradicts policy")
		}
	})
}
