package permissions

import (
	"encoding/json"
	"errors"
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
