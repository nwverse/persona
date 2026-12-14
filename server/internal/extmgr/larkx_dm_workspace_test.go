package extmgr

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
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

func TestLarkxDMWorkspaceBackendDefaultsToWorker(t *testing.T) {
	if got := workspaceBackendForTurn(larkxDMGuestConfig{}); got != assistantwire.WorkspaceBackendWorker {
		t.Fatalf("empty backend = %q, want worker", got)
	}
	if got := workspaceBackendForTurn(larkxDMGuestConfig{WorkspaceBackend: assistantwire.WorkspaceBackendGuest}); got != assistantwire.WorkspaceBackendGuest {
		t.Fatalf("guest backend = %q", got)
	}
	if got := workspaceBackendForTurn(larkxDMGuestConfig{WorkspaceBackend: "bogus"}); got != assistantwire.WorkspaceBackendWorker {
		t.Fatalf("unknown backend must fall back to worker, got %q", got)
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
