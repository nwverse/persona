package profileexport

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/permissionmodel"
	"github.com/nwverse/persona/server/internal/permissionmodel/modelwire"
)

func TestPortableSettings(t *testing.T) {
	profile := newProfile()
	for key, raw := range map[string]string{
		"assistant":                          `{"notes":"# About\n","main":"unwanted","launcher":"desk","machine_id":"old-host","timezone":"UTC","memory_dreaming":true,"leaders":["unwanted"]}`,
		"assistant.tasks":                    `[{"title":"Briefing","repeat":"daily","time":"08:00","session_id":"unwanted","last_run":"unwanted","start_grant":{"config_fingerprint":"unwanted"}}]`,
		"assistant.directions":               `{"unwanted":{"name":"Garden","notes":"Seeds","progress":{"doing":"planting","links":["unwanted"]}},"ended":{"name":"unwanted","ended_at":"yesterday"}}`,
		"model_config.main":                  `{"binding":{"model":"small","provider":"desk","apiKey":"unwanted"}}`,
		"model_profiles":                     `{"profiles":[{"name":"Focus","tiers":{"fast":{"launcher":"desk","private_key":"unwanted"}}}]}`,
		"launchers.managed":                  `[{"name":"desk","key_sealed":"unwanted","headers_sealed":"unwanted","env":{"other":"unwanted"}}]`,
		"ui_placements/device/hub/assistant": `{"tabs":["mail"]}`,
		"agents.grouping":                    `"project"`, "modules": `{"disabled":["sample"]}`,
	} {
		var value any
		if err := json.Unmarshal([]byte(raw), &value); err != nil {
			t.Fatal(err)
		}
		profile.setting(key, value)
	}
	for _, key := range strings.Fields(`node_model.desk sessions.archived.x assistant.acceptance assistant.completed_task_stops assistant.pr_feedback_log assistant.card_ledger.new assistant.runs agents.tool_loops model_profiles.state launchers.machine_keys unknown`) {
		profile.setting(key, "unwanted")
	}
	if profile.about != "# About\n" {
		t.Fatalf("about = %q", profile.about)
	}
	data, err := json.Marshal([]any{profile.preferences, profile.models, profile.layout, profile.routines, profile.directions})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "unwanted") {
		t.Fatalf("runtime or credential leaked: %s", data)
	}
	for _, want := range []string{"UTC", "description", "memory_dreaming", "desk", "old-host", "Briefing", "08:00", "Garden", "planting", "small", "Focus", "mail", "project", "sample"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("missing %q in %s", want, data)
		}
	}
}

func TestRedaction(t *testing.T) {
	var config any
	if err := json.Unmarshal([]byte(`{"mode":"dark","nested":[{"accessToken":"hidden","myKey":"hidden","secret":"hidden","PaSsWoRd":"hidden","sealed":"hidden","value":"Bearer hidden","url":"https://user:hidden@example.com"}]}`), &config); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(portable(config))
	if err != nil || strings.Contains(string(data), "hidden") || !strings.Contains(string(data), "dark") {
		t.Fatalf("redaction = %s, %v", data, err)
	}
}

func TestCredentialBoundaries(t *testing.T) {
	for _, text := range []string{"--password hidden", "--api-key hidden", "Authorization: Basic hidden", "https://example.com/?access_token=hidden", "-----BEGIN OPENSSH PRIVATE KEY-----", "key=hidden", "secret.key: hidden"} {
		if portable(text) == text {
			t.Errorf("unfiltered credential form: %s", text)
		}
	}
	if portable("Basic gardening tips") != "Basic gardening tips" {
		t.Fatal("redacted normal prose")
	}
	for _, key := range catalogKeys {
		profile := newProfile()
		profile.setting(key, true)
		if profile.preferences[key].(map[string]any)["description"] == "" {
			t.Error("no description:", key)
		}
	}
	profile := newProfile()
	profile.setting("agents.prefs", map[string]any{"pins": []any{"hidden"}, "view": map[string]any{"sort": "unread"}})
	profile.setting("execution.channels", []any{map[string]any{"name": "personal-api", "credential": "hidden", "key_reference_sealed": "hidden"}})
	profile.setting("assistant.tasks", []any{map[string]any{"wake_on": map[string]any{"source": "feed", "woke": map[string]any{"text": "hidden"}}}})
	raw, err := json.Marshal([]any{profile.routines, profile.models, profile.layout, profile.checklist()})
	if err != nil || strings.Contains(string(raw), "hidden") || !strings.Contains(string(raw), "personal-api") || !strings.Contains(string(raw), "unread") || !strings.Contains(string(raw), "feed") {
		t.Fatalf("bad projection: %s", raw)
	}
}

func policyBoolPtr(v bool) *bool { return &v }

func TestPermissionPolicyExportRestoreRoundTrip(t *testing.T) {
	strict, _ := permissionmodel.Preset(modelwire.PresetStrictControl)
	dev, _ := permissionmodel.Preset(modelwire.PresetDeveloperVelocity)
	custody, _ := permissionmodel.Preset(modelwire.PresetFullCustody)
	custom := permissionmodel.DeveloperVelocityPreset()
	custom.Trigger.AutomationRules = []modelwire.AutomationRuleSpec{{
		ID: "r1", Source: "webhook", AllowedActions: []string{"read"}, TargetAllowlist: []string{"repo/*"},
	}}
	custom.Trigger.ExternalAllowedActions = []string{"send"}
	custom.Personal.MoneySpending = modelwire.PersonalDomainPolicy{Tier: modelwire.PersonalAutoWithinScope,
		Scope: modelwire.ScopeLimits{PerTransactionCapCents: 500, DailyCapCents: 1000,
			AllowedMerchants: []string{"shop.example"}, AllowedRecipients: []string{"me@example.com"}}}
	custom.Personal.HealthPrivacy = modelwire.PersonalDomainPolicy{Tier: modelwire.PersonalAutoWithinScope,
		Scope: modelwire.ScopeLimits{AllowedChannels: []string{"clinic.example"}}}
	custom.Personal.SpeakingAsOwner = modelwire.PersonalDomainPolicy{Tier: modelwire.PersonalAutoWithinScope,
		Scope: modelwire.ScopeLimits{AllowedChannels: []string{"chat.example"}}}
	custom.Credentials.PasswordsLogin = modelwire.CredentialDomainPolicy{Tier: modelwire.CredentialManagedVaultAutoFill,
		AllowedVaultTargets: []string{"vault://login/*"}}
	customEmpty := permissionmodel.DefaultPolicy()
	customEmpty.Personal.MoneySpending = modelwire.PersonalDomainPolicy{Tier: modelwire.PersonalAutoWithinScope}
	customEmpty.Personal.SpeakingAsOwner = modelwire.PersonalDomainPolicy{Tier: modelwire.PersonalFullDelegation}

	stale := custom
	stale.Trigger.AutomationRules = []modelwire.AutomationRuleSpec{{
		ID: "stale", Source: "schedule", AllowedActions: []string{"write"}, TargetAllowlist: []string{"repo/stale"},
	}}
	stale.Trigger.ExternalAllowedActions = []string{"write"}
	stale.Personal.MoneySpending.Scope.AllowedChannels = []string{"stale.example"}
	stale.Personal.SpeakingAsOwner.Scope.AllowedRecipients = []string{"stale@example.com"}
	stale.Credentials.PasswordsLogin.AllowedVaultTargets = []string{"vault://stale/*"}

	for _, tc := range []struct {
		name   string
		policy modelwire.Policy
		preset modelwire.PresetName
	}{
		{"strict_control", strict, modelwire.PresetStrictControl},
		{"developer_velocity", dev, modelwire.PresetDeveloperVelocity},
		{"full_custody", custody, modelwire.PresetFullCustody},
		{"custom_scoped", custom, modelwire.PresetCustom},
		{"custom_empty_scope", customEmpty, modelwire.PresetCustom},
	} {
		raw, err := json.Marshal(tc.policy)
		if err != nil {
			t.Fatal(err)
		}
		var stored any
		if err := json.Unmarshal(raw, &stored); err != nil {
			t.Fatal(err)
		}
		profile := newProfile()
		profile.setting("assistant", map[string]any{"permission_policy": stored, "launcher": "claude"})
		entry, ok := profile.preferences["assistant.permission_policy"].(map[string]any)
		if !ok || entry["description"] == "" || entry["value"] == nil {
			t.Fatalf("%s: exported permission_policy missing: %+v", tc.name, profile.preferences)
		}
		exported, err := json.Marshal(entry["value"])
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(exported), `"scope"`) {
			t.Fatalf("%s: exported policy lost personal scope: %s", tc.name, exported)
		}
		restored, code, err := permissions.ValidatePermissionPolicyHTTP(exported, policyBoolPtr(true), stale)
		if err != nil || code != "" {
			t.Fatalf("%s: exported policy rejected on restore: code=%q err=%v\n%s", tc.name, code, err, exported)
		}
		if !permissionmodel.EqualPolicy(restored, tc.policy) {
			t.Fatalf("%s: restored policy drifted:\ngot=%+v\nwant=%+v", tc.name, restored, tc.policy)
		}
		if preset := permissionmodel.MatchingPreset(restored); preset != tc.preset {
			t.Fatalf("%s: restored preset %q, want %q", tc.name, preset, tc.preset)
		}
	}
}

func TestPermissionTierExportAndRestoreGuide(t *testing.T) {
	profile := newProfile()
	profile.setting("assistant", map[string]any{
		"permission_policy": map[string]any{
			"preset":    "custom",
			"unwanted":  "drop-me",
			"workspace": map[string]any{"tier": "auto_edit", "confirm_high_risk_changes": true},
			"trigger":   map[string]any{"automation_tier": "rule_allowlist", "external_tier": "read_only_draft"},
			"personal":  map[string]any{"money_spending": map[string]any{"tier": "auto_within_scope", "scope": map[string]any{"daily_cap_cents": 1000}}},
			"credentials": map[string]any{
				"passwords_login": map[string]any{"tier": "managed_vault_auto_fill", "allowed_vault_targets": []any{"vault://login/*", "secret=hidden"}},
				"second_factor":   map[string]any{"tier": "owner_isolated_only"},
				"unknown_domain":  map[string]any{"tier": "full_delegation"},
			},
		},
		"permission_tier":         "acceptEdits",
		"default_permission_mode": "acceptEdits",
		"orchestration_policy":    "guided",
		"launcher":                "claude",
	})
	entry, ok := profile.preferences["assistant.permission_tier"].(map[string]any)
	if !ok || entry["value"] != "acceptEdits" || entry["description"] == "" {
		t.Fatalf("authoritative permission_tier missing from settings export: %+v", profile.preferences)
	}
	defaults, _ := profile.models["defaults"].(map[string]any)
	if defaults["default_permission_mode"] != "acceptEdits" {
		t.Fatalf("legacy default_permission_mode not kept in models export: %+v", profile.models)
	}
	if _, ok := profile.preferences["assistant.orchestration_policy"]; !ok {
		t.Fatalf("orchestration policy preference missing: %+v", profile.preferences)
	}
	policyEntry, ok := profile.preferences["assistant.permission_policy"].(map[string]any)
	if !ok || policyEntry["description"] == "" || policyEntry["value"] == nil {
		t.Fatalf("canonical 3+1 permission_policy missing from settings export: %+v", profile.preferences)
	}
	policyValue, _ := policyEntry["value"].(map[string]any)
	if _, leaked := policyValue["unwanted"]; leaked {
		t.Fatal("unknown top-level policy field exported")
	}
	if policyValue["preset"] != "custom" {
		t.Fatalf("preset dropped: %+v", policyValue)
	}
	trigger, _ := policyValue["trigger"].(map[string]any)
	workspace, _ := policyValue["workspace"].(map[string]any)
	if trigger["automation_tier"] != "rule_allowlist" || trigger["external_tier"] != "read_only_draft" ||
		workspace["tier"] != "auto_edit" || workspace["confirm_high_risk_changes"] != true {
		t.Fatalf("defined top-level policy fields dropped: %+v", policyValue)
	}
	credentials, _ := policyValue["credentials"].(map[string]any)
	if _, leaked := credentials["unknown_domain"]; leaked {
		t.Fatal("unknown credential domain exported")
	}
	passwords, _ := credentials["passwords_login"].(map[string]any)
	targets, _ := passwords["allowed_vault_targets"].([]any)
	if passwords["tier"] != "managed_vault_auto_fill" || len(targets) != 2 || targets[0] != "vault://login/*" || targets[1] != "[redacted]" {
		t.Fatalf("3+1 credentials schema not exported cleanly: %+v", policyValue)
	}
	if credentials["second_factor"] == nil {
		t.Fatalf("credential domain dropped: %+v", credentials)
	}
	personal, _ := policyValue["personal"].(map[string]any)
	money, _ := personal["money_spending"].(map[string]any)
	scope, _ := money["scope"].(map[string]any)
	if money["tier"] != "auto_within_scope" || scope["daily_cap_cents"] != 1000 {
		t.Fatalf("personal policy fields dropped: %+v", policyValue)
	}
	raw, _ := json.Marshal(policyValue)
	if strings.Contains(string(raw), "hidden") || strings.Contains(string(raw), "drop-me") {
		t.Fatalf("dropped or secret policy content leaked in export: %s", raw)
	}
	for _, want := range []string{"assistant.permission_policy", "assistant.permission_tier", "authoritative", "default_permission_mode", "orchestration_policy", "explicit confirmation", "never silently elevate"} {
		if !strings.Contains(guide, want) {
			t.Errorf("restore guide lacks %q", want)
		}
	}
}
