package extmgr

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/guestworkspace"
)

func TestLarkxDMWorkspaceGrantIsDefaultOffAndRequiresExactPair(t *testing.T) {
	cfg := larkxDMGuestConfig{
		Enabled: true, Mode: larkxDMModeShadow, Senders: map[string]bool{"u1": true, "u2": true},
		WorkspaceGrants: []larkxWorkspaceGrant{{Sender: "u1", Chat: "dm1", Profile: "example", CodeRead: true}},
	}
	if _, ok := cfg.workspaceGrant("u1", "dm1"); ok {
		t.Fatal("default settings activated a workspace grant")
	}
	cfg.WorkspaceEnabled = true
	grant, ok := cfg.workspaceGrant("u1", "dm1")
	if !ok {
		t.Fatal("exact sender and chat were refused")
	}
	if names := grant.tools(); len(names) != 1 || names[0] != guestworkspace.CodeRead {
		t.Fatalf("grant exposed unexpected tools: %v", names)
	}
	if grant.AutoSend {
		t.Fatal("a grant without an explicit auto-send setting sent automatically")
	}
	cfg.WorkspaceGrants[0].AutoSend = true
	if grant, ok := cfg.workspaceGrant("u1", "dm1"); !ok || !grant.AutoSend {
		t.Fatal("the exact grant lost its auto-send setting")
	}
	if _, ok := cfg.workspaceGrant("u1", "dm2"); ok {
		t.Fatal("same visitor in a different chat inherited permission")
	}
	if _, ok := cfg.workspaceGrant("u2", "dm1"); ok {
		t.Fatal("another visitor inherited permission")
	}
	cfg.WorkspaceGrants[0].CodeRead = false
	if _, ok := cfg.workspaceGrant("u1", "dm1"); ok {
		t.Fatal("grant without an enabled tool was accepted")
	}
}

// The legacy guest_dm_workspace_backend setting is removed but must decode without error so old saved configs
// (which contain "worker"/"guest") keep loading; research always runs in the native guest session now.
func TestLarkxDMWorkspaceIgnoresLegacyBackendSetting(t *testing.T) {
	var cfg larkxDMGuestConfig
	provider := offeredTool{ext: &extension.Extension{Record: extension.Record{Config: json.RawMessage(`{
		"guest_dm_workspace_enabled": true,
		"guest_dm_workspace_backend": "worker",
		"guest_dm_workspace_grants": [{"sender_id":"u1","chat_id":"dm1","profile":"example","code_read":true}]
	}`)}}}
	applyLarkxWorkspaceConfig(&cfg, provider)
	if !cfg.WorkspaceEnabled || len(cfg.WorkspaceGrants) != 1 {
		t.Fatalf("legacy backend value broke config loading: %+v", cfg)
	}
}

func TestLarkxDMWorkspaceRevocationCancelsActiveOperations(t *testing.T) {
	var state larkxDMState
	c1, finish1 := state.workspaceContext(t.Context())
	defer finish1()
	c2, finish2 := state.workspaceContext(t.Context())
	defer finish2()
	state.cancelWorkspace("unrelated")
	if c1.Err() != nil || c2.Err() != nil {
		t.Fatal("unrelated change canceled workspace access")
	}
	state.cancelWorkspace(larkxWorkspaceProviderID)
	if c1.Err() != context.Canceled || c2.Err() != context.Canceled {
		t.Fatal("provider change did not immediately revoke running access")
	}
}
