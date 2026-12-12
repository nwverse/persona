package models

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestRoleContractValidation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		tiers map[string]ModelTier
	}{
		{"invalid delegation", map[string]ModelTier{"dev": {Launcher: "claude", DelegationMode: "sometimes"}}},
		{"readonly with write permission", map[string]ModelTier{"dev": {Launcher: "claude", Readonly: true, PermissionMode: "bypassPermissions"}}},
		{"readonly with default permission", map[string]ModelTier{"dev": {Launcher: "claude", Readonly: true, PermissionMode: "acceptEdits"}}},
		{"system role cannot be read-only", map[string]ModelTier{SuperviseRole: {Launcher: "claude", Readonly: true}}},
		{"system role cannot always delegate", map[string]ModelTier{SuperviseRole: {Launcher: "claude", DelegationMode: assistantwire.DelegationModeAlways}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := checkModelTiers(tc.tiers, len(tc.tiers), nil, nil); err == nil {
				t.Fatalf("validation accepted %+v", tc.tiers)
			}
		})
	}
	if err := checkModelTiers(map[string]ModelTier{"dev": {
		Launcher: "claude", Readonly: true, PermissionMode: "plan", DelegationMode: assistantwire.DelegationModeAlways,
	}}, 1, nil, nil); err != nil {
		t.Fatalf("valid read-only role was refused: %v", err)
	}
}

func TestReadonlyRoleRefusesWriteAndLocksReadOnlyStart(t *testing.T) {
	s, _, _ := policyService(t)
	ctx := context.Background()
	readonly := policyTier("")
	readonly.Readonly = true
	putTierProfilesL3(t, s, "economy", map[string]ModelTier{"readonly": readonly}, nil)

	name, policy, found, err := s.RolePolicy(ctx, "@readonly")
	if err != nil || !found || !policy.Readonly || name != "readonly" {
		t.Fatalf("role policy = %q %+v, %v, found %v", name, policy, err, found)
	}

	request := func(capability, mode string) LaunchResolveReq {
		return LaunchResolveReq{
			Draft: assistantwire.LaunchDraftInput{Machine: "server", Workdir: "/tmp", Preset: "readonly",
				Capability: capability, LegacyPermissionMode: mode},
			DraftFn: launchadapt.DraftFromTaskPlan, TaskDispatch: true, SkipPresenceCheck: true,
			Caller: assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
		}
	}
	for _, tc := range []struct{ capability, mode string }{{"workspace", ""}, {"full", ""}, {"", "bypassPermissions"}, {"", "acceptEdits"}} {
		if _, pick, err := s.ResolveLaunch(ctx, request(tc.capability, tc.mode)); err == nil {
			t.Fatalf("capability %q mode %q: start resolved on %+v, want a read-only refusal", tc.capability, tc.mode, pick)
		}
	}

	resolved, pick, err := s.ResolveLaunch(ctx, request("", ""))
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Capability != "readonly" || resolved.LegacyMode != "plan" {
		t.Fatalf("a read-only role start resolved to %+v", resolved)
	}
	if pick == nil || !pick.Tier.Readonly || pick.Name != "readonly" || pick.Dispatch().Args["readonly_role"] != true {
		t.Fatalf("read-only pick = %+v", pick)
	}
}

func TestProfileRoleContractPutPreservesOmissionAndResetsExplicitly(t *testing.T) {
	s, _, st := modelService(t)
	ctx := context.Background()
	storeProfiles(t, st, ModelProfile{ID: "custom", Name: "Custom", Tiers: map[string]ModelTier{"dev": {
		Launcher: "claude", Model: "m0", Readonly: true, DelegationMode: assistantwire.DelegationModeAlways,
	}}})
	read := func() (ModelTier, int64) {
		t.Helper()
		ps, _, err := s.ReadModelProfiles(ctx)
		if err != nil || len(ps.Profiles) != 1 {
			t.Fatalf("profiles = %+v, %v", ps.Profiles, err)
		}
		return ps.Profiles[0].Tiers["dev"], ps.Revision
	}
	put := func(body string, status int) {
		t.Helper()
		if r := request(s, http.MethodPut, "/api/v1/model-profiles/custom", body); r.Code != status {
			t.Fatalf("PUT = %d, want %d: %s", r.Code, status, r.Body.String())
		}
	}

	tier, revision := read()
	put(fmt.Sprintf(`{"revision":%d,"name":"Custom","tiers":{"dev":{"launcher":"claude","model":"m1"}}}`, revision), http.StatusOK)
	tier, revision = read()
	if !tier.Readonly || tier.Delegation() != assistantwire.DelegationModeAlways || tier.Model != "m1" {
		t.Fatalf("older PUT lost the role contract: %+v", tier)
	}
	put(fmt.Sprintf(`{"revision":%d,"name":"Custom","tiers":{"dev":{"launcher":"claude","model":"m1","readonly":false,"delegation_mode":"prefer"}}}`, revision), http.StatusOK)
	tier, revision = read()
	if tier.Readonly || tier.DelegationMode != "" {
		t.Fatalf("explicit reset was ignored: %+v", tier)
	}
	put(fmt.Sprintf(`{"revision":%d,"name":"Custom","tiers":{"dev":{"launcher":"claude","model":"m1","delegation_mode":"sometimes"}}}`, revision), http.StatusBadRequest)
}

func TestRolePolicyDefaultAndUnknown(t *testing.T) {
	s, _, _ := policyService(t)
	ctx := context.Background()
	if _, _, found, err := s.RolePolicy(ctx, "missing"); err != nil || found {
		t.Fatalf("unknown role = found %v, err %v", found, err)
	}
	// With collaboration roles off, an unnamed start uses the Agents binding, not a role.
	if _, _, found, err := s.RolePolicy(ctx, ""); err != nil || found {
		t.Fatalf("unnamed role with roles off = found %v, err %v", found, err)
	}
}

// task_plan's read-only role contract (PlanRoles.LockReadonly) and task_spawn's (RoleReadonly), moved out of the root
// package's tasks_plan.go and task_spawn.go.
func TestPlanRolesLockReadonlyRole(t *testing.T) {
	s, _, _ := policyService(t)
	ctx := context.Background()
	readonly := policyTier("")
	readonly.Readonly = true
	putTierProfilesL3(t, s, "economy", map[string]ModelTier{"readonly": readonly, "writer": policyTier("")}, nil)
	if !s.RoleReadonly(ctx, "@readonly") || s.RoleReadonly(ctx, "writer") || s.RoleReadonly(ctx, "missing") {
		t.Fatal("RoleReadonly does not follow the roles' read-only contract")
	}
	switchReads := 0
	roles := s.PlanRoles(func(context.Context) bool { switchReads++; return false })
	for _, tc := range []struct {
		tier, capability, permission string
		readonly, locked, refused    bool
	}{
		{tier: "readonly", locked: true},
		{tier: "readonly", permission: "plan", locked: true},
		{tier: "readonly", capability: "workspace", refused: true},
		{tier: "readonly", permission: "bypassPermissions", refused: true},
		{tier: "readonly", permission: "bypassPermissions", readonly: true, locked: true},
		{tier: "writer", permission: "bypassPermissions"},
		{tier: "missing", capability: "full"},
		{tier: "", permission: "bypassPermissions"},
	} {
		locked, err := roles.LockReadonly(ctx, tc.tier, tc.capability, tc.permission, tc.readonly)
		if locked != tc.locked || (err != nil) != tc.refused {
			t.Errorf("%+v: locked %v, err %v", tc, locked, err)
		}
	}
	if switchReads != 1 {
		t.Fatalf("the collaboration-roles switch was read %d times, want once (for the task naming no role)", switchReads)
	}
}
