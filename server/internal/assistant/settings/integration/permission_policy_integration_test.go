package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/assistant/settings/savedtest"
	"github.com/nwverse/persona/server/internal/permissionmodel"
	"github.com/nwverse/persona/server/internal/permissionmodel/modelwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type permissionPolicyView struct {
	PermissionTier                string                            `json:"permission_tier"`
	PermissionTierExplicit        bool                              `json:"permission_tier_explicit"`
	EffectiveTier                 string                            `json:"effective_tier"`
	LegacyMixed                   bool                              `json:"legacy_mixed"`
	ReconciliationRequired        bool                              `json:"reconciliation_required"`
	LegacyAgentMode               string                            `json:"legacy_agent_mode"`
	AssistantPolicy               string                            `json:"assistant_policy"`
	PermissionTierMigrationHint   string                            `json:"permission_tier_migration_hint"`
	DefaultPermissionMode         string                            `json:"default_permission_mode"`
	OrchestrationPolicy           string                            `json:"orchestration_policy"`
	AutoApproveReversibleSettings bool                              `json:"auto_approve_reversible_settings"`
	ParkWatchAutoApprove          bool                              `json:"park_watch_auto_approve"`
	PermissionPolicy              modelwire.PolicyProjection        `json:"permission_policy"`
	PermissionMigration           modelwire.PermissionMigrationView `json:"permission_migration"`
}

func readPolicyView(t *testing.T, svc *assistant.Service, path string) permissionPolicyView {
	t.Helper()
	w := assistantHTTPRequest(t, svc, http.MethodGet, path, "assistant", "full", "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET %s = %d %s", path, w.Code, w.Body.String())
	}
	var view permissionPolicyView
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	return view
}

func requirePolicyParity(t *testing.T, svc *assistant.Service) (permissionPolicyView, permissionPolicyView) {
	t.Helper()
	assistantView := readPolicyView(t, svc, "/api/v1/assistant")
	modelView := readPolicyView(t, svc, "/api/v1/model-config")
	if !permissionmodel.EqualPolicy(assistantView.PermissionPolicy.Policy, modelView.PermissionPolicy.Policy) ||
		assistantView.PermissionPolicy.Preset != modelView.PermissionPolicy.Preset ||
		!reflect.DeepEqual(assistantView.PermissionMigration, modelView.PermissionMigration) ||
		assistantView.PermissionTierExplicit != modelView.PermissionTierExplicit ||
		assistantView.EffectiveTier != modelView.EffectiveTier ||
		assistantView.LegacyMixed != modelView.LegacyMixed ||
		assistantView.ReconciliationRequired != modelView.ReconciliationRequired ||
		assistantView.LegacyAgentMode != modelView.LegacyAgentMode ||
		assistantView.AssistantPolicy != modelView.AssistantPolicy {
		t.Fatalf("assistant and model-config 3+1 projections differ:\nassistant=%+v\nmodel-config=%+v", assistantView, modelView)
	}
	return assistantView, modelView
}

func putPolicyView(t *testing.T, svc *assistant.Service, body string, wantStatus int) *permissionPolicyView {
	t.Helper()
	w := assistantHTTPRequest(t, svc, http.MethodPut, "/api/v1/assistant", "assistant", "full", body)
	if w.Code != wantStatus {
		t.Fatalf("PUT /api/v1/assistant %s = %d %s, want %d", body, w.Code, w.Body.String(), wantStatus)
	}
	if wantStatus != http.StatusOK {
		return nil
	}
	var view permissionPolicyView
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	return &view
}

func approvePolicyTool(t *testing.T, svc *assistant.Service, hub *permissionSettingsHub, args string, wantClass proto.DecisionClass) proto.ToolResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- svc.Tool(ctx, assistant.ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: json.RawMessage(args)})
	}()
	select {
	case card := <-hub.cards:
		if wantClass != "" && card.DecisionClass != wantClass {
			t.Fatalf("card.DecisionClass = %q, want %q", card.DecisionClass, wantClass)
		}
		yes := true
		raw, _ := json.Marshal(proto.Resolution{Allow: &yes})
		if _, err := svc.Action(ctx, assistant.Action{Op: "answer", InteractionID: card.ID, Answer: raw}); err != nil {
			t.Fatalf("approve card: %v", err)
		}
	case res := <-done:
		t.Fatalf("expected confirmation card for %s, got immediate result err=%v %q", args, res.IsError, toolText(res))
	case <-ctx.Done():
		t.Fatalf("timed out waiting for card on %s", args)
	}
	res := <-done
	if res.IsError {
		t.Fatalf("tool %s failed: %s", args, toolText(res))
	}
	return res
}

func TestPermissionPolicyHTTPToolAndModelConfigParity(t *testing.T) {
	ctx := t.Context()
	st := &platformtest.MemStore{}
	if err := st.PutSetting(ctx, settings.ProfileKey, assistant.Settings{Launcher: "claude"}); err != nil {
		t.Fatal(err)
	}
	modelRecord := map[string]any{"binding": map[string]any{"model": "small", "provider": "desk"}}
	if err := st.PutSetting(ctx, "model_config.kb", modelRecord); err != nil {
		t.Fatal(err)
	}
	beforeModel, _ := st.Raw("model_config.kb")
	hub := newPermissionSettingsHub()
	s := newPermissionManager(t, hub, st, "assistant")

	// Fresh install projects the safe legacy migration without escalation and matches on both endpoints.
	initial, _ := requirePolicyParity(t, s)
	if initial.PermissionPolicy.Preset != modelwire.PresetCustom ||
		initial.PermissionPolicy.Workspace.Tier != modelwire.WorkspaceAskEveryTime || !initial.PermissionPolicy.Workspace.ConfirmHighRiskChanges ||
		initial.PermissionPolicy.Trigger.AutomationTier != modelwire.AutomationDraft ||
		initial.PermissionPolicy.Trigger.ExternalTier != modelwire.ExternalReadOnlyDraft ||
		initial.PermissionPolicy.Personal.MoneySpending.Tier != modelwire.PersonalAskEveryTime ||
		initial.PermissionPolicy.Credentials.PasswordsLogin.Tier != modelwire.CredentialOwnerIsolatedOnly ||
		initial.PermissionMigration.Source != modelwire.MigrationSourceLegacyMigration ||
		initial.PermissionMigration.LegacyMixed || initial.PermissionMigration.ReconciliationRequired {
		t.Fatalf("fresh 3+1 projection = %+v %+v", initial.PermissionPolicy, initial.PermissionMigration)
	}

	// Explicit preset writes escalate only with owner confirmation.
	w := assistantHTTPRequest(t, s, http.MethodPut, "/api/v1/assistant", "assistant", "full", `{"permission_policy":{"preset":"developer_velocity"}}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("unconfirmed preset = %d %s", w.Code, w.Body.String())
	}
	var errBody struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &errBody); err != nil || errBody.Code != permissions.CodePermissionPolicyConfirmRequired {
		t.Fatalf("unconfirmed preset error = %s, want code=%s", w.Body.String(), permissions.CodePermissionPolicyConfirmRequired)
	}
	if got, _ := requirePolicyParity(t, s); got.PermissionPolicy.Workspace.Tier != modelwire.WorkspaceAskEveryTime {
		t.Fatalf("state changed after refused preset write: %+v", got.PermissionPolicy)
	}
	// Malformed or conflicting permission_policy bodies fail closed with HTTP 400 and leave state untouched.
	for _, body := range []string{
		`{"permission_policy":null}`,
		`{"permission_policy":{}}`,
		`{"permission_policy":{"workspace":null}}`,
		`{"permission_policy":{"workspace":{}}}`,
		`{"permission_policy":{"preset":"custom"}}`,
		`{"permission_policy":{"preset":123}}`,
		`{"permission_policy":{"preset":"strict_control"},"permission_tier":"default"}`,
		`{"permission_policy":{"workspace":{"unknown":true}}}`,
		`{"permission_policy":{"workspace":{"tier":"nope"}}}`,
	} {
		w := assistantHTTPRequest(t, s, http.MethodPut, "/api/v1/assistant", "assistant", "full", body)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("PUT %s = %d %s, want 400", body, w.Code, w.Body.String())
		}
	}
	if got, _ := requirePolicyParity(t, s); got.PermissionPolicy.Workspace.Tier != modelwire.WorkspaceAskEveryTime {
		t.Fatalf("state changed after malformed permission_policy writes: %+v", got.PermissionPolicy)
	}

	confirmed := putPolicyView(t, s, `{"permission_policy":{"preset":"developer_velocity"},"confirm_autonomous":true}`, http.StatusOK)
	if confirmed == nil || confirmed.PermissionPolicy.Preset != modelwire.PresetDeveloperVelocity ||
		confirmed.PermissionPolicy.Workspace.Tier != modelwire.WorkspaceFullAccess || !confirmed.PermissionPolicy.Workspace.ConfirmHighRiskChanges ||
		confirmed.PermissionPolicy.Trigger.AutomationTier != modelwire.AutomationRuleAllowlist ||
		confirmed.PermissionPolicy.Trigger.ExternalTier != modelwire.ExternalReadOnlyDraft ||
		confirmed.PermissionPolicy.Personal.SpeakingAsOwner.Tier != modelwire.PersonalAskEveryTime ||
		confirmed.PermissionPolicy.Credentials.PolicySettingsMutation.Tier != modelwire.CredentialOwnerIsolatedOnly ||
		confirmed.PermissionMigration.Source != modelwire.MigrationSourceExplicitPolicy || confirmed.PermissionMigration.ReconciliationRequired ||
		confirmed.PermissionTier != proto.ModeBypass || confirmed.DefaultPermissionMode != proto.ModeBypass ||
		confirmed.OrchestrationPolicy != permissions.OrchestrationAutonomous || !confirmed.AutoApproveReversibleSettings || !confirmed.ParkWatchAutoApprove {
		t.Fatalf("confirmed developer velocity view = %+v", confirmed)
	}
	afterPreset, _ := requirePolicyParity(t, s)
	if !permissionmodel.EqualPolicy(afterPreset.PermissionPolicy.Policy, confirmed.PermissionPolicy.Policy) {
		t.Fatalf("parity after preset write = %+v", afterPreset.PermissionPolicy)
	}

	// Permission edits never mutate model or speed settings.
	afterModel, _ := st.Raw("model_config.kb")
	if !reflect.DeepEqual(beforeModel, afterModel) {
		t.Fatalf("permission edit mutated model settings: before=%s after=%s", beforeModel, afterModel)
	}
	var stored assistant.Settings
	if found, err := st.Setting(ctx, settings.ProfileKey, &stored); err != nil || !found {
		t.Fatalf("read stored profile: %v %v", found, err)
	}
	if stored.Launcher != "claude" {
		t.Fatalf("permission edit mutated launcher: %q", stored.Launcher)
	}

	// Explicit block writes merge with the canonical policy and keep both endpoints aligned.
	blockView := putPolicyView(t, s, `{"permission_policy":{"workspace":{"tier":"auto_edit"},"personal":{"speaking_as_owner":{"tier":"auto_within_scope","scope":{"daily_cap_cents":2000,"allowed_channels":["chat.example"],"allowed_recipients":["me@example.com"]}}}},"confirm_autonomous":true}`, http.StatusOK)
	if blockView == nil || blockView.PermissionPolicy.Workspace.Tier != modelwire.WorkspaceAutoEdit ||
		blockView.PermissionPolicy.Personal.SpeakingAsOwner.Tier != modelwire.PersonalAutoWithinScope ||
		blockView.PermissionPolicy.Personal.SpeakingAsOwner.Scope.DailyCapCents != 2000 ||
		blockView.PermissionPolicy.Personal.MoneySpending.Tier != modelwire.PersonalAskEveryTime ||
		blockView.PermissionTier != "acceptEdits" || blockView.OrchestrationPolicy != permissions.OrchestrationGuided {
		t.Fatalf("block write view = %+v", blockView)
	}
	requirePolicyParity(t, s)

	// persona_settings reads and writes the same single server state source.
	getRes := s.Tool(ctx, assistant.ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"get","key":"assistant.permission_policy"}`)})
	if getRes.IsError {
		t.Fatalf("get permission_policy: %s", toolText(getRes))
	}
	var gotPolicy modelwire.Policy
	if err := json.Unmarshal([]byte(toolText(getRes)), &gotPolicy); err != nil {
		t.Fatalf("get permission_policy JSON: %v %s", err, toolText(getRes))
	}
	if !permissionmodel.EqualPolicy(gotPolicy, blockView.PermissionPolicy.Policy) {
		t.Fatalf("tool get = %+v, want %+v", gotPolicy, blockView.PermissionPolicy.Policy)
	}
	approvePolicyTool(t, s, hub, `{"action":"set","key":"assistant.permission_policy","value":{"preset":"strict_control"}}`, "")
	toolView, _ := requirePolicyParity(t, s)
	if toolView.PermissionPolicy.Preset != modelwire.PresetStrictControl ||
		toolView.PermissionPolicy.Workspace.Tier != modelwire.WorkspaceAskEveryTime ||
		toolView.PermissionPolicy.Trigger.ExternalTier != modelwire.ExternalIgnore ||
		toolView.PermissionMigration.Source != modelwire.MigrationSourceExplicitPolicy {
		t.Fatalf("tool write strict_control view = %+v %+v", toolView.PermissionPolicy, toolView.PermissionMigration)
	}

	// Escalating tool writes require an in-person owner card and persist through the same state.
	approvePolicyTool(t, s, hub, `{"action":"set","key":"assistant.permission_policy","value":{"preset":"full_custody"}}`, proto.DecisionInPerson)
	custody, _ := requirePolicyParity(t, s)
	if custody.PermissionPolicy.Preset != modelwire.PresetFullCustody ||
		custody.PermissionPolicy.Workspace.Tier != modelwire.WorkspaceFullAccess || custody.PermissionPolicy.Workspace.ConfirmHighRiskChanges ||
		custody.PermissionPolicy.Personal.SpeakingAsOwner.Tier != modelwire.PersonalFullDelegation ||
		custody.PermissionPolicy.Credentials.PasswordsLogin.Tier != modelwire.CredentialFullDelegation ||
		custody.PermissionPolicy.Trigger.ExternalTier != modelwire.ExternalFullDelegation ||
		custody.PermissionTier != proto.ModeBypass || custody.OrchestrationPolicy != permissions.OrchestrationAutonomous {
		t.Fatalf("full custody tool write view = %+v", custody)
	}

	// A batch mixing the canonical policy with legacy permission keys is rejected as conflicting.
	conflict := s.Tool(ctx, assistant.ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"batch","changes":[{"action":"set","key":"assistant.permission_policy","value":{"preset":"strict_control"}},{"action":"set","key":"assistant.permission_tier","value":"default"}]}`)})
	if !conflict.IsError {
		t.Fatalf("expected conflicting permission_policy + permission_tier batch to fail, got %q", toolText(conflict))
	}
}

func TestPermissionPolicyRollingUpgradeAndLegacyMixedSafety(t *testing.T) {
	ctx := t.Context()

	// Legacy mixed profile: bypassPermissions with guided orchestration never silently elevates.
	mixed := &platformtest.MemStore{}
	if err := mixed.PutSetting(ctx, settings.ProfileKey, assistant.Settings{
		Permissions: savedtest.With(permissions.Settings{}, "default_permission_mode", proto.ModeBypass, "orchestration_policy", permissions.OrchestrationGuided),
	}); err != nil {
		t.Fatal(err)
	}
	hub := newPermissionSettingsHub()
	s := newPermissionManager(t, hub, mixed, "assistant")
	view, _ := requirePolicyParity(t, s)
	if view.PermissionPolicy.Workspace.Tier != modelwire.WorkspaceAskEveryTime ||
		view.PermissionMigration.Source != modelwire.MigrationSourceLegacyMixed ||
		!view.PermissionMigration.LegacyMixed || !view.PermissionMigration.ReconciliationRequired ||
		view.PermissionTier != proto.ModeDefault || view.EffectiveTier != proto.ModeDefault {
		t.Fatalf("legacy mixed view = %+v %+v", view.PermissionPolicy, view.PermissionMigration)
	}
	// Unconfirmed explicit preset escalation from the mixed profile is refused; confirmed write reconciles it.
	w := assistantHTTPRequest(t, s, http.MethodPut, "/api/v1/assistant", "assistant", "full", `{"permission_policy":{"preset":"developer_velocity"}}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("unconfirmed preset from mixed = %d %s", w.Code, w.Body.String())
	}
	reconciled := putPolicyView(t, s, `{"permission_policy":{"preset":"developer_velocity"},"confirm_autonomous":true}`, http.StatusOK)
	if reconciled == nil || reconciled.PermissionPolicy.Preset != modelwire.PresetDeveloperVelocity ||
		reconciled.PermissionMigration.Source != modelwire.MigrationSourceExplicitPolicy || reconciled.PermissionMigration.LegacyMixed {
		t.Fatalf("reconciled mixed view = %+v", reconciled)
	}

	// Legacy clients sending only legacy keys keep working and stay aligned with the canonical policy.
	downgraded := putPolicyView(t, s, `{"permission_tier":"default"}`, http.StatusOK)
	if downgraded == nil || downgraded.PermissionPolicy.Workspace.Tier != modelwire.WorkspaceAskEveryTime ||
		!downgraded.PermissionPolicy.Workspace.ConfirmHighRiskChanges || downgraded.PermissionTier != proto.ModeDefault ||
		downgraded.OrchestrationPolicy != permissions.OrchestrationGuided ||
		downgraded.PermissionMigration.Source != modelwire.MigrationSourceExplicitPolicy {
		t.Fatalf("legacy downgrade view = %+v", downgraded)
	}
	requirePolicyParity(t, s)

	// A legacy client cannot escalate to full access without confirmation.
	w = assistantHTTPRequest(t, s, http.MethodPut, "/api/v1/assistant", "assistant", "full", `{"permission_tier":"bypassPermissions"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("legacy unconfirmed full access = %d %s", w.Code, w.Body.String())
	}
	legacyFull := putPolicyView(t, s, `{"permission_tier":"bypassPermissions","confirm_autonomous":true}`, http.StatusOK)
	if legacyFull == nil || legacyFull.PermissionPolicy.Workspace.Tier != modelwire.WorkspaceFullAccess ||
		!legacyFull.PermissionPolicy.Workspace.ConfirmHighRiskChanges ||
		legacyFull.PermissionTier != proto.ModeBypass || legacyFull.OrchestrationPolicy != permissions.OrchestrationAutonomous {
		t.Fatalf("legacy confirmed full access view = %+v", legacyFull)
	}
	// Legacy orchestration_policy=guided downgrades the canonical workspace block too.
	guided := putPolicyView(t, s, `{"orchestration_policy":"guided"}`, http.StatusOK)
	if guided == nil || guided.PermissionPolicy.Workspace.Tier != modelwire.WorkspaceAskEveryTime ||
		guided.PermissionTier != proto.ModeDefault || guided.OrchestrationPolicy != permissions.OrchestrationGuided {
		t.Fatalf("legacy guided downgrade view = %+v", guided)
	}
	requirePolicyParity(t, s)

	// A legacy profile without canonical storage migrates losslessly and flags full access for reconciliation.
	legacyOnly := &platformtest.MemStore{}
	if err := legacyOnly.PutSetting(ctx, settings.ProfileKey, assistant.Settings{
		Permissions: savedtest.With(permissions.Settings{}, "permission_tier", proto.ModeBypass,
			"default_permission_mode", proto.ModeBypass, "orchestration_policy", permissions.OrchestrationAutonomous,
			"auto_approve_reversible_settings", ptrBool(true)),
		ParkWatchAutoApprove: ptrBool(true),
	}); err != nil {
		t.Fatal(err)
	}
	legacySvc := newPermissionManager(t, hub, legacyOnly, "assistant")
	legacyView, _ := requirePolicyParity(t, legacySvc)
	if legacyView.PermissionPolicy.Workspace.Tier != modelwire.WorkspaceFullAccess ||
		legacyView.PermissionMigration.Source != modelwire.MigrationSourceLegacyMigration ||
		!legacyView.PermissionMigration.ReconciliationRequired || legacyView.PermissionMigration.LegacyMixed {
		t.Fatalf("legacy full-access view = %+v %+v", legacyView.PermissionPolicy, legacyView.PermissionMigration)
	}
	// Re-saving the same legacy full-access mode is not a new escalation.
	w = assistantHTTPRequest(t, legacySvc, http.MethodPut, "/api/v1/assistant", "assistant", "full", `{"default_permission_mode":"bypassPermissions"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("legacy-only same full-access mode = %d %s", w.Code, w.Body.String())
	}
	// A legacy profile without full access cannot escalate default_permission_mode without confirmation.
	legacyDefault := &platformtest.MemStore{}
	if err := legacyDefault.PutSetting(ctx, settings.ProfileKey, assistant.Settings{
		Permissions: savedtest.With(permissions.Settings{}, "permission_tier", proto.ModeDefault, "default_permission_mode", proto.ModeDefault, "orchestration_policy", permissions.OrchestrationGuided),
	}); err != nil {
		t.Fatal(err)
	}
	defaultSvc := newPermissionManager(t, hub, legacyDefault, "assistant")
	w = assistantHTTPRequest(t, defaultSvc, http.MethodPut, "/api/v1/assistant", "assistant", "full", `{"default_permission_mode":"bypassPermissions"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("legacy unconfirmed escalation = %d %s", w.Code, w.Body.String())
	}
}

func TestPermissionPolicyFullDocumentRoundTrip(t *testing.T) {
	ctx := t.Context()
	st := &platformtest.MemStore{}
	if err := st.PutSetting(ctx, settings.ProfileKey, assistant.Settings{Launcher: "claude"}); err != nil {
		t.Fatal(err)
	}
	hub := newPermissionSettingsHub()
	s := newPermissionManager(t, hub, st, "assistant")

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
	staleRaw, err := json.Marshal(stale)
	if err != nil {
		t.Fatal(err)
	}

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
		// Start from a destination with stale scope limits, rules, actions and vault targets.
		putPolicyView(t, s, `{"permission_policy":`+string(staleRaw)+`,"confirm_autonomous":true}`, http.StatusOK)

		raw, err := json.Marshal(tc.policy)
		if err != nil {
			t.Fatal(err)
		}
		applied := putPolicyView(t, s, `{"permission_policy":`+string(raw)+`,"confirm_autonomous":true}`, http.StatusOK)
		if applied == nil || !permissionmodel.EqualPolicy(applied.PermissionPolicy.Policy, tc.policy) ||
			applied.PermissionPolicy.Preset != tc.preset {
			t.Fatalf("%s: full document write over stale destination = %+v, want %+v", tc.name, applied, tc.policy)
		}
		requirePolicyParity(t, s)

		// GET -> PUT roundtrip of the complete policy blocks returned by both endpoints.
		view, _ := requirePolicyParity(t, s)
		blocks, err := json.Marshal(view.PermissionPolicy.Policy)
		if err != nil {
			t.Fatal(err)
		}
		roundTrip := putPolicyView(t, s, `{"permission_policy":`+string(blocks)+`}`, http.StatusOK)
		if roundTrip == nil || !permissionmodel.EqualPolicy(roundTrip.PermissionPolicy.Policy, tc.policy) ||
			roundTrip.PermissionPolicy.Preset != tc.preset {
			t.Fatalf("%s: GET -> PUT roundtrip = %+v, want %+v", tc.name, roundTrip, tc.policy)
		}
		requirePolicyParity(t, s)

		// persona_settings get -> set roundtrip of the complete policy document.
		getRes := s.Tool(ctx, assistant.ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "main-1",
			Arguments: json.RawMessage(`{"action":"get","key":"assistant.permission_policy"}`)})
		if getRes.IsError {
			t.Fatalf("%s: tool get: %s", tc.name, toolText(getRes))
		}
		var gotPolicy modelwire.Policy
		if err := json.Unmarshal([]byte(toolText(getRes)), &gotPolicy); err != nil {
			t.Fatalf("%s: tool get JSON: %v %s", tc.name, err, toolText(getRes))
		}
		if !permissionmodel.EqualPolicy(gotPolicy, tc.policy) {
			t.Fatalf("%s: tool get = %+v, want %+v", tc.name, gotPolicy, tc.policy)
		}
		setRes := s.Tool(ctx, assistant.ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "main-1",
			Arguments: json.RawMessage(`{"action":"set","key":"assistant.permission_policy","value":` + toolText(getRes) + `}`)})
		if setRes.IsError {
			t.Fatalf("%s: tool set roundtrip: %s", tc.name, toolText(setRes))
		}
		afterSet, _ := requirePolicyParity(t, s)
		if !permissionmodel.EqualPolicy(afterSet.PermissionPolicy.Policy, tc.policy) ||
			afterSet.PermissionPolicy.Preset != tc.preset {
			t.Fatalf("%s: tool set roundtrip state = %+v, want %+v", tc.name, afterSet.PermissionPolicy, tc.policy)
		}
	}
}

func ptrBool(v bool) *bool { return &v }
