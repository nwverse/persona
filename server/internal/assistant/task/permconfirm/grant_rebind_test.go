package permconfirm_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestReadonlyGrantRebindsWritableRoleAndIsolatedWorkspace(t *testing.T) {
	grant := db.TodoDecisionRow{
		ID: "dec_review", SourceMachine: "box", ExecutionMode: proto.ModeBypass,
		ExecutionWorkspace: "/code/app", ExecutionRole: "review",
		ExecutionLauncher: "claude", ExecutionHost: "herdr", ExecutionAgent: "claude",
	}
	for _, tc := range []struct {
		name, cwd, mode, existing string
		readonlyGrant, isolated   bool
		wantErr                   bool
	}{
		{name: "same existing workspace", cwd: "/code/app", mode: assistantwire.WorkspaceModeExisting, existing: "/code/app", readonlyGrant: true},
		{name: "new isolated worktree", cwd: "/code/app", mode: assistantwire.WorkspaceModeNew, readonlyGrant: true},
		{name: "new isolated worktree on another source", cwd: "/code/other", mode: assistantwire.WorkspaceModeNew, readonlyGrant: true},
		{name: "scratch isolated workspace", cwd: "", mode: assistantwire.WorkspaceModeScratch, readonlyGrant: true},
		{name: "space isolated workspace", cwd: "", mode: assistantwire.WorkspaceModeSpace, readonlyGrant: true},
		{name: "readonly grant cannot move an existing checkout", cwd: "/code/other", mode: assistantwire.WorkspaceModeExisting, existing: "/code/other", readonlyGrant: true, wantErr: true},
		{name: "ordinary grant still pins the workspace", cwd: "/code/app", mode: assistantwire.WorkspaceModeNew, readonlyGrant: false, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd := tc.cwd
			workspace := &assistantwire.TaskWorkspace{Mode: tc.mode, Existing: tc.existing}
			err := permconfirm.BindWorkspace(grant, "/home/user", "", "claude", "herdr", "dev", tc.cwd, "box", proto.ModeBypass, "", func(a, b string) bool { return a == b }, &cwd, &workspace, tc.readonlyGrant, nil)
			if tc.wantErr != errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
				t.Fatalf("BindWorkspace = %v, wantErr=%v", err, tc.wantErr)
			}
			if err != nil {
				return
			}
			machine, policy, tier, launcher, decisionID, source, permission := "", "", "dev", "", "", "", ""
			var caller *string
			var approved, preserve bool
			permconfirm.BindGrantFields(grant, tc.readonlyGrant, &machine, &policy, &tier, &launcher, &decisionID, &source, &permission, &caller, &approved, &preserve, "fixed")
			if tier != "dev" || machine != "box" || permission != proto.ModeBypass || decisionID != grant.ID || caller == nil || *caller != proto.ModeBypass || !approved || !preserve {
				t.Fatalf("bound fields: machine=%q tier=%q permission=%q decision=%q caller=%v approved=%v preserve=%v", machine, tier, permission, decisionID, caller, approved, preserve)
			}
		})
	}
}

func TestBindGrantFieldsPinsOrdinaryRole(t *testing.T) {
	grant := db.TodoDecisionRow{ID: "dec_dev", SourceMachine: "box", ExecutionMode: proto.ModeDefault, ExecutionRole: "dev", ExecutionLauncher: "claude"}
	machine, policy, tier, launcher, decisionID, source, permission := "", "", "other", "", "", "", ""
	var caller *string
	var approved, preserve bool
	permconfirm.BindGrantFields(grant, false, &machine, &policy, &tier, &launcher, &decisionID, &source, &permission, &caller, &approved, &preserve, "fixed")
	if tier != "dev" {
		t.Fatalf("ordinary grant tier = %q, want dev", tier)
	}
}

func TestValidateExecutionStartReadonlyGrantRole(t *testing.T) {
	grant := db.TodoDecisionRow{
		ID: "dec_review", SourceMachine: "box", ExecutionMode: proto.ModeBypass,
		ExecutionWorkspace: "/code/app", ExecutionRole: "review",
		ExecutionLauncher: "claude", ExecutionHost: "herdr", ExecutionAgent: "claude",
	}
	fit := models.StartAgent{Agent: "claude", Snapshot: "claude", Source: "zshrc"}
	devLaunch := assistantwire.ResolvedLaunchWire{Preset: "dev", LegacyLauncher: "claude", Host: "herdr", Capability: "full", LegacyMode: proto.ModeBypass}
	if err := permconfirm.ValidateExecutionStart(false, proto.ModeBypass, "box", "herdr", "box", grant.ID, devLaunch, fit, grant, true, true); err != nil {
		t.Fatalf("writable role rebind refused: %v", err)
	}
	if err := permconfirm.ValidateExecutionStart(false, proto.ModeBypass, "box", "herdr", "box", grant.ID, devLaunch, fit, grant, true, false); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("ordinary grant accepted another role: %v", err)
	}
	reviewLaunch := assistantwire.ResolvedLaunchWire{Preset: "review", LegacyLauncher: "claude", Host: "herdr", Capability: "readonly", LegacyMode: proto.ModeBypass}
	if err := permconfirm.ValidateExecutionStart(false, proto.ModeBypass, "box", "herdr", "box", grant.ID, reviewLaunch, fit, grant, true, true); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("read-only role launch accepted for execution: %v", err)
	}
	if err := permconfirm.ValidateExecutionStart(false, proto.ModeDefault, "box", "herdr", "box", grant.ID, devLaunch, fit, grant, true, true); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("mode drift accepted: %v", err)
	}
}

func TestPreResolvedWritableGrantAllowsIsolatedWorkspaceAndKeepsFullCapability(t *testing.T) {
	grant := db.TodoDecisionRow{
		ID: "dec_pre", SourceMachine: "box", ExecutionMode: proto.ModeBypass,
		ExecutionWorkspace: "/wt/app/task/todo_1", ExecutionRole: "dev",
		ExecutionLauncher: "claude", ExecutionHost: "herdr", ExecutionAgent: "claude",
	}
	cwd := "/code/app"
	workspace := &assistantwire.TaskWorkspace{Mode: assistantwire.WorkspaceModeNew}
	if err := permconfirm.BindWorkspace(grant, "/home/me", "", "claude", "herdr", "dev", cwd, "box", proto.ModeBypass, "full", func(a, b string) bool { return a == b }, &cwd, &workspace, false, nil); err != nil {
		t.Fatalf("pre-resolved isolated workspace refused: %v", err)
	}
	// The old repository workspace remains pinned for an ordinary grant.
	old := grant
	old.ExecutionWorkspace = "/code/app"
	cwd2 := "/code/app"
	workspace2 := &assistantwire.TaskWorkspace{Mode: assistantwire.WorkspaceModeNew}
	if err := permconfirm.BindWorkspace(old, "/home/me", "", "claude", "herdr", "dev", cwd2, "box", proto.ModeBypass, "full", func(a, b string) bool { return a == b }, &cwd2, &workspace2, false, nil); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("ordinary grant accepted a new workspace: %v", err)
	}
	// Full access keeps its full capability: the isolated workspace does not narrow it to workspace.
	cwd3 := "/code/app"
	workspace3 := &assistantwire.TaskWorkspace{Mode: assistantwire.WorkspaceModeNew}
	if err := permconfirm.BindWorkspace(grant, "/home/me", "", "claude", "herdr", "dev", cwd3, "box", proto.ModeBypass, "full", func(a, b string) bool { return a == b }, &cwd3, &workspace3, false, nil); err != nil {
		t.Fatalf("full capability rejected for pre-resolved workspace: %v", err)
	}
}

// A pre-resolved writable offer records the writable role and an isolated scratch workspace. Binding the continuation
// leaves the scratch task's empty cwd, and the admitted scratch path is the only launch directory its confirmed card
// accepts.
func TestPreResolvedScratchGrantBindsAdmittedWorkspace(t *testing.T) {
	const scratch = "/home/example/home/.persona/scratch/todo_1"
	grant := db.TodoDecisionRow{
		ID: "dec_pre_scratch", SourceMachine: "box", ExecutionMode: proto.ModeBypass,
		ExecutionWorkspace: scratch, ExecutionRole: "dev",
		ExecutionLauncher: "claude", ExecutionHost: "herdr", ExecutionAgent: "claude",
	}
	cwd := ""
	workspace := &assistantwire.TaskWorkspace{Mode: assistantwire.WorkspaceModeScratch}
	if err := permconfirm.BindWorkspace(grant, "/home/example/home", "", "claude", "herdr", "dev", cwd, "box", proto.ModeBypass, "", func(a, b string) bool { return a == b }, &cwd, &workspace, false, nil); err != nil {
		t.Fatalf("pre-resolved scratch grant refused: %v", err)
	}
	if cwd != "" || workspace.Mode != assistantwire.WorkspaceModeScratch {
		t.Fatalf("bound scratch workspace = cwd %q, workspace %+v", cwd, workspace)
	}
	preview := assistantwire.TaskPermissionPreview{Effective: proto.ModeBypass, Workspace: scratch, RoleHandle: "dev"}
	resolved := &assistantwire.TaskWorkspaceResolved{Machine: "box", Path: scratch}
	params := map[string]any{"cwd": scratch, "permission_mode": proto.ModeBypass}
	if err := permconfirm.CheckLaunchParams(grant.ID, &preview, scratch, proto.ModeBypass, resolved, params); err != nil {
		t.Fatalf("admitted scratch launch refused: %v", err)
	}
	if err := permconfirm.CheckLaunchParams(grant.ID, &preview, "", proto.ModeBypass, resolved, params); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("pre-admission cwd accepted: %v", err)
	}
	drifted := map[string]any{"cwd": "/tmp/other", "permission_mode": proto.ModeBypass}
	if err := permconfirm.CheckLaunchParams(grant.ID, &preview, "/tmp/other", proto.ModeBypass, &assistantwire.TaskWorkspaceResolved{Machine: "box", Path: "/tmp/other"}, drifted); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("drifted scratch launch accepted: %v", err)
	}
}

// Ordinary /start without a PermissionConfirmation but bound to an ExecutionDecisionID must still fail closed when the
// admitted worktree differs from the approved grant workspace, and pass when it matches.
func TestCheckAdmittedWorkspaceRequiresAuthorizedTarget(t *testing.T) {
	const wt = "/wt/app/task/todo_1"
	grant := db.TodoDecisionRow{ID: "dec_ws", SourceMachine: "box", ExecutionMode: proto.ModeBypass,
		ExecutionWorkspace: wt, ExecutionRole: "dev", ExecutionLauncher: "claude", ExecutionAgent: "claude"}
	resolved := &assistantwire.TaskWorkspaceResolved{Machine: "box", Path: wt}
	if err := permconfirm.CheckAdmittedWorkspace(grant.ID, nil, resolved, grant, true, false, false, nil); err != nil {
		t.Fatalf("matching admitted worktree refused: %v", err)
	}
	other := &assistantwire.TaskWorkspaceResolved{Machine: "box", Path: "/wt/app/task/other"}
	if err := permconfirm.CheckAdmittedWorkspace(grant.ID, nil, other, grant, true, false, false, nil); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("mismatched admitted worktree accepted: %v", err)
	}
	if err := permconfirm.CheckAdmittedWorkspace(grant.ID, nil, nil, grant, true, false, false, nil); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("missing admitted workspace accepted: %v", err)
	}
	if err := permconfirm.CheckAdmittedWorkspace(grant.ID, nil, resolved, grant, false, false, false, nil); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("missing grant accepted: %v", err)
	}
	confirmation := &assistantwire.TaskPermissionPreview{Workspace: wt, Effective: proto.ModeBypass}
	if err := permconfirm.CheckAdmittedWorkspace("", confirmation, resolved, db.TodoDecisionRow{}, false, false, false, nil); err != nil {
		t.Fatalf("matching confirmed worktree refused: %v", err)
	}
	if err := permconfirm.CheckAdmittedWorkspace("", confirmation, other, db.TodoDecisionRow{}, false, false, false, nil); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("mismatched confirmed worktree accepted: %v", err)
	}
	if err := permconfirm.CheckAdmittedWorkspace(grant.ID, confirmation, resolved, grant, true, false, false, nil); err != nil {
		t.Fatalf("matching grant and confirmation refused: %v", err)
	}
	drifted := &assistantwire.TaskPermissionPreview{Workspace: "/wt/app/other", Effective: proto.ModeBypass}
	if err := permconfirm.CheckAdmittedWorkspace(grant.ID, drifted, resolved, grant, true, false, false, nil); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("drifted confirmation accepted: %v", err)
	}
	cwd := wt
	workspace := &assistantwire.TaskWorkspace{Mode: assistantwire.WorkspaceModeNew}
	if err := permconfirm.BindWorkspace(grant, "/home/me", "", "claude", "", "dev", cwd, "box", proto.ModeBypass, "full", func(a, b string) bool { return a == b }, &cwd, &workspace, false, resolved); err != nil {
		t.Fatalf("admitted pre-resolved worktree refused: %v", err)
	}
	cwd2 := wt
	workspace2 := &assistantwire.TaskWorkspace{Mode: assistantwire.WorkspaceModeNew}
	if err := permconfirm.BindWorkspace(grant, "/home/me", "", "claude", "", "dev", cwd2, "box", proto.ModeBypass, "full", func(a, b string) bool { return a == b }, &cwd2, &workspace2, false, other); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("mismatched admitted worktree bind accepted: %v", err)
	}
}

// A legacy execution grant recorded from a read-only role may bind a newly admitted isolated workspace at the start
// path, while existing checkouts and ordinary grants stay pinned to the recorded workspace.
func TestLegacyReadonlyGrantAdmittedIsolatedRebindBoundaries(t *testing.T) {
	grant := db.TodoDecisionRow{
		ID: "dec_legacy", SourceMachine: "box", ExecutionMode: proto.ModeBypass,
		ExecutionWorkspace: "/code/app", ExecutionRole: "review",
		ExecutionLauncher: "claude", ExecutionHost: "herdr", ExecutionAgent: "claude",
	}
	same := func(a, b string) bool { return a == b }
	for _, tc := range []struct {
		name, mode, cwd, runDir, resolvedPath string
		readonlyGrant, hasResolved            bool
		wantOK                                bool
	}{
		{name: "new worktree admitted", mode: assistantwire.WorkspaceModeNew, cwd: "/wt/app/todo_1", runDir: "/wt/app/todo_1", resolvedPath: "/wt/app/todo_1", readonlyGrant: true, hasResolved: true, wantOK: true},
		{name: "scratch admitted", mode: assistantwire.WorkspaceModeScratch, cwd: "/home/user/.persona/scratch/todo_1", runDir: "/home/user/.persona/scratch/todo_1", resolvedPath: "/home/user/.persona/scratch/todo_1", readonlyGrant: true, hasResolved: true, wantOK: true},
		{name: "space admitted", mode: assistantwire.WorkspaceModeSpace, cwd: "/space/app/todo_1", runDir: "/space/app/todo_1", resolvedPath: "/space/app/todo_1", readonlyGrant: true, hasResolved: true, wantOK: true},
		{name: "readonly grant existing same checkout", mode: assistantwire.WorkspaceModeExisting, cwd: "/code/app", runDir: "/code/app", resolvedPath: "/code/app", readonlyGrant: true, hasResolved: true, wantOK: true},
		{name: "readonly grant existing other checkout refused", mode: assistantwire.WorkspaceModeExisting, cwd: "/code/other", runDir: "/code/other", resolvedPath: "/code/other", readonlyGrant: true, hasResolved: true, wantOK: false},
		{name: "ordinary grant isolated new path refused", mode: assistantwire.WorkspaceModeNew, cwd: "/wt/app/todo_1", runDir: "/wt/app/todo_1", resolvedPath: "/wt/app/todo_1", readonlyGrant: false, hasResolved: true, wantOK: false},
		{name: "readonly grant relative admitted path refused", mode: assistantwire.WorkspaceModeNew, cwd: "wt/app/todo_1", runDir: "wt/app/todo_1", resolvedPath: "wt/app/todo_1", readonlyGrant: true, hasResolved: true, wantOK: false},
		{name: "readonly grant pre-admission without resolved", mode: assistantwire.WorkspaceModeNew, cwd: "/code/app", runDir: "/code/app", readonlyGrant: true, hasResolved: false, wantOK: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd := tc.cwd
			existing := "/code/app"
			if tc.mode != assistantwire.WorkspaceModeExisting {
				existing = ""
			}
			workspace := &assistantwire.TaskWorkspace{Mode: tc.mode, Existing: existing}
			var resolved *assistantwire.TaskWorkspaceResolved
			if tc.hasResolved {
				resolved = &assistantwire.TaskWorkspaceResolved{Machine: "box", Path: tc.resolvedPath}
			}
			err := permconfirm.BindWorkspace(grant, "/home/user", "", "claude", "herdr", "dev", tc.runDir, "box",
				proto.ModeBypass, "full", same, &cwd, &workspace, tc.readonlyGrant, resolved)
			if tc.wantOK != (err == nil) {
				t.Fatalf("BindWorkspace = %v, wantOK=%v", err, tc.wantOK)
			}
			if err != nil && !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
				t.Fatalf("unexpected error kind: %v", err)
			}
		})
	}
}

func TestCheckAdmittedWorkspaceReadonlyRebindFailsClosed(t *testing.T) {
	grant := db.TodoDecisionRow{
		ID: "dec_legacy", SourceMachine: "box", ExecutionMode: proto.ModeBypass,
		ExecutionWorkspace: "/code/app", ExecutionRole: "review",
		ExecutionLauncher: "claude", ExecutionHost: "herdr", ExecutionAgent: "claude",
	}
	resolved := &assistantwire.TaskWorkspaceResolved{Machine: "box", Path: "/wt/app/todo_1"}
	if err := permconfirm.CheckAdmittedWorkspace(grant.ID, nil, resolved, grant, true, true, true, nil); err != nil {
		t.Fatalf("admitted isolated rebind refused: %v", err)
	}
	confirmation := &assistantwire.TaskPermissionPreview{Workspace: "/wt/app/todo_1", Effective: proto.ModeBypass}
	if err := permconfirm.CheckAdmittedWorkspace(grant.ID, confirmation, resolved, grant, true, true, true, nil); err != nil {
		t.Fatalf("admitted isolated rebind with matching confirmation refused: %v", err)
	}
	oldConfirmation := &assistantwire.TaskPermissionPreview{Workspace: "/code/app", Effective: proto.ModeBypass}
	if err := permconfirm.CheckAdmittedWorkspace(grant.ID, oldConfirmation, resolved, grant, true, true, true, nil); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("old confirmation accepted for isolated rebind: %v", err)
	}
	if err := permconfirm.CheckAdmittedWorkspace(grant.ID, nil, nil, grant, true, true, true, nil); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("missing resolved accepted for isolated rebind: %v", err)
	}
	relative := &assistantwire.TaskWorkspaceResolved{Machine: "box", Path: "wt/app/todo_1"}
	if err := permconfirm.CheckAdmittedWorkspace(grant.ID, nil, relative, grant, true, true, true, nil); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("relative resolved accepted for isolated rebind: %v", err)
	}
	if err := permconfirm.CheckAdmittedWorkspace(grant.ID, nil, resolved, grant, false, true, true, nil); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("missing grant accepted for isolated rebind: %v", err)
	}
	badGrant := grant
	badGrant.ExecutionWorkspace = "code/app"
	if err := permconfirm.CheckAdmittedWorkspace(grant.ID, nil, resolved, badGrant, true, true, true, nil); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("relative grant workspace accepted for isolated rebind: %v", err)
	}
	emptyGrant := grant
	emptyGrant.ExecutionWorkspace = ""
	if err := permconfirm.CheckAdmittedWorkspace(grant.ID, nil, resolved, emptyGrant, true, true, true, nil); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("empty grant workspace accepted for isolated rebind: %v", err)
	}
	if err := permconfirm.CheckAdmittedWorkspace(grant.ID, nil, resolved, grant, true, true, false, nil); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("readonly non-isolated rebind accepted: %v", err)
	}
	if err := permconfirm.CheckAdmittedWorkspace(grant.ID, nil, resolved, grant, true, false, true, nil); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("ordinary isolated rebind accepted: %v", err)
	}
}

func TestCheckAdmittedWorkspaceRejectsMachineMismatch(t *testing.T) {
	grant := db.TodoDecisionRow{ID: "dec_machine", SourceMachine: "box", ExecutionMode: proto.ModeBypass,
		ExecutionWorkspace: "/code/app", ExecutionRole: "review", ExecutionLauncher: "claude", ExecutionAgent: "claude"}
	isolated := &assistantwire.TaskWorkspaceResolved{Machine: "box", Path: "/wt/app/todo_1"}
	samePath := &assistantwire.TaskWorkspaceResolved{Machine: "box", Path: "/code/app"}

	for _, tc := range []struct {
		name             string
		resolved         *assistantwire.TaskWorkspaceResolved
		sourceMachine    string
		readonly, isoSep bool
		wantOK           bool
	}{
		{name: "rebind same machine", resolved: isolated, sourceMachine: "box", readonly: true, isoSep: true, wantOK: true},
		{name: "rebind other machine", resolved: &assistantwire.TaskWorkspaceResolved{Machine: "mac", Path: isolated.Path}, sourceMachine: "box", readonly: true, isoSep: true},
		{name: "rebind empty resolved machine", resolved: &assistantwire.TaskWorkspaceResolved{Path: isolated.Path}, sourceMachine: "box", readonly: true, isoSep: true},
		{name: "rebind empty grant machine", resolved: isolated, sourceMachine: "", readonly: true, isoSep: true},
		{name: "non-rebind same machine", resolved: samePath, sourceMachine: "box", isoSep: false, wantOK: true},
		{name: "non-rebind other machine", resolved: &assistantwire.TaskWorkspaceResolved{Machine: "mac", Path: samePath.Path}, sourceMachine: "box"},
		{name: "non-rebind empty resolved machine", resolved: &assistantwire.TaskWorkspaceResolved{Path: samePath.Path}, sourceMachine: "box"},
		{name: "non-rebind empty grant machine", resolved: samePath, sourceMachine: ""},
		{name: "both machines empty", resolved: &assistantwire.TaskWorkspaceResolved{Path: samePath.Path}, sourceMachine: "", wantOK: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := grant
			g.SourceMachine = tc.sourceMachine
			err := permconfirm.CheckAdmittedWorkspace(g.ID, nil, tc.resolved, g, true, tc.readonly, tc.isoSep, nil)
			if (err == nil) != tc.wantOK {
				t.Fatalf("CheckAdmittedWorkspace = %v, wantOK=%v", err, tc.wantOK)
			}
			if err != nil && !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
				t.Fatalf("unexpected error kind: %v", err)
			}
		})
	}
}

func TestBindWorkspaceRejectsMachineMismatch(t *testing.T) {
	grant := db.TodoDecisionRow{ID: "dec_machine", SourceMachine: "box", ExecutionMode: proto.ModeBypass,
		ExecutionWorkspace: "/code/app", ExecutionRole: "review", ExecutionLauncher: "claude", ExecutionHost: "herdr", ExecutionAgent: "claude"}
	same := func(a, b string) bool { return a == b }
	for _, tc := range []struct {
		name, resolvedMachine string
		sourceMachine         string
		wantOK                bool
	}{
		{name: "same machine beats legacy read-only rebind", resolvedMachine: "box", sourceMachine: "box", wantOK: true},
		{name: "other machine refuses legacy read-only rebind", resolvedMachine: "mac", sourceMachine: "box"},
		{name: "empty resolved machine refuses legacy read-only rebind", resolvedMachine: "", sourceMachine: "box"},
		{name: "empty grant machine refuses resolved machine", resolvedMachine: "box", sourceMachine: ""},
		{name: "both empty machines allow rebind", resolvedMachine: "", sourceMachine: "", wantOK: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := grant
			g.SourceMachine = tc.sourceMachine
			cwd := "/wt/app/todo_1"
			workspace := &assistantwire.TaskWorkspace{Mode: assistantwire.WorkspaceModeNew}
			resolved := &assistantwire.TaskWorkspaceResolved{Machine: tc.resolvedMachine, Path: cwd}
			err := permconfirm.BindWorkspace(g, "/home/user", "", "claude", "herdr", "dev", cwd, tc.resolvedMachine,
				proto.ModeBypass, "", same, &cwd, &workspace, true, resolved)
			if (err == nil) != tc.wantOK {
				t.Fatalf("BindWorkspace = %v, wantOK=%v", err, tc.wantOK)
			}
			if err != nil && !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
				t.Fatalf("unexpected error kind: %v", err)
			}
		})
	}
}

func TestCheckAdmittedWorkspaceAcceptsPhysicalMachineAlias(t *testing.T) {
	grant := db.TodoDecisionRow{ID: "dec_alias", SourceMachine: "box", ExecutionMode: proto.ModeBypass,
		ExecutionWorkspace: "/code/app", ExecutionRole: "review", ExecutionLauncher: "claude", ExecutionAgent: "claude"}
	alias := func(a, b string) bool {
		return a != "" && b != "" && strings.TrimSuffix(a, "-renamed") == strings.TrimSuffix(b, "-renamed")
	}
	renamed := &assistantwire.TaskWorkspaceResolved{Machine: "box-renamed", Path: "/wt/app/todo_1"}
	if err := permconfirm.CheckAdmittedWorkspace(grant.ID, nil, renamed, grant, true, true, true, alias); err != nil {
		t.Fatalf("physical machine alias refused: %v", err)
	}
	if err := permconfirm.CheckAdmittedWorkspace(grant.ID, nil, renamed, grant, true, true, true, nil); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("nil sameMachine did not fall back to exact machine equality: %v", err)
	}
	other := &assistantwire.TaskWorkspaceResolved{Machine: "mac", Path: "/wt/app/todo_1"}
	if err := permconfirm.CheckAdmittedWorkspace(grant.ID, nil, other, grant, true, true, true, alias); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("different physical machine accepted: %v", err)
	}
	always := func(a, b string) bool { return true }
	for _, tc := range []struct{ name, source, machine string }{
		{name: "empty grant machine", source: "", machine: "box-renamed"},
		{name: "empty resolved machine", source: "box", machine: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := grant
			g.SourceMachine = tc.source
			r := *renamed
			r.Machine = tc.machine
			if err := permconfirm.CheckAdmittedWorkspace(g.ID, nil, &r, g, true, true, true, always); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
				t.Fatalf("one-sided empty machine accepted: %v", err)
			}
		})
	}
}

func TestBindWorkspaceAcceptsPhysicalMachineAlias(t *testing.T) {
	grant := db.TodoDecisionRow{ID: "dec_alias", SourceMachine: "box", ExecutionMode: proto.ModeBypass,
		ExecutionWorkspace: "/code/app", ExecutionRole: "review", ExecutionLauncher: "claude", ExecutionHost: "herdr", ExecutionAgent: "claude"}
	alias := func(a, b string) bool {
		return a != "" && b != "" && strings.TrimSuffix(a, "-renamed") == strings.TrimSuffix(b, "-renamed")
	}
	cwd := "/wt/app/todo_1"
	workspace := &assistantwire.TaskWorkspace{Mode: assistantwire.WorkspaceModeNew}
	resolved := &assistantwire.TaskWorkspaceResolved{Machine: "box-renamed", Path: cwd}
	if err := permconfirm.BindWorkspace(grant, "/home/user", "", "claude", "herdr", "dev", cwd, "box-renamed",
		proto.ModeBypass, "", alias, &cwd, &workspace, true, resolved); err != nil {
		t.Fatalf("physical machine alias refused by BindWorkspace: %v", err)
	}
	cwdExact, wsExact := cwd, &assistantwire.TaskWorkspace{Mode: assistantwire.WorkspaceModeNew}
	if err := permconfirm.BindWorkspace(grant, "/home/user", "", "claude", "herdr", "dev", cwdExact, "box-renamed",
		proto.ModeBypass, "", nil, &cwdExact, &wsExact, true, resolved); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("nil sameMachine accepted alias: %v", err)
	}
	cwdOther, wsOther := cwd, &assistantwire.TaskWorkspace{Mode: assistantwire.WorkspaceModeNew}
	other := &assistantwire.TaskWorkspaceResolved{Machine: "mac", Path: cwd}
	if err := permconfirm.BindWorkspace(grant, "/home/user", "", "claude", "herdr", "dev", cwdOther, "mac",
		proto.ModeBypass, "", alias, &cwdOther, &wsOther, true, other); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("different physical machine accepted by BindWorkspace: %v", err)
	}
}

func TestBindWorkspaceRejectsEmptyGrantMachineWithoutResolved(t *testing.T) {
	always := func(a, b string) bool { return true }
	grant := db.TodoDecisionRow{ID: "dec_alias", SourceMachine: "", ExecutionMode: proto.ModeBypass,
		ExecutionWorkspace: "/code/app", ExecutionRole: "dev", ExecutionLauncher: "claude", ExecutionHost: "herdr", ExecutionAgent: "claude"}
	cwd := "/code/app"
	workspace := &assistantwire.TaskWorkspace{Mode: assistantwire.WorkspaceModeExisting, Existing: "/code/app"}
	if err := permconfirm.BindWorkspace(grant, "/home/user", "", "claude", "herdr", "dev", cwd, "box",
		proto.ModeBypass, "full", always, &cwd, &workspace, false, nil); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("empty grant machine accepted without resolved workspace: %v", err)
	}
	grant.SourceMachine = "box"
	if err := permconfirm.BindWorkspace(grant, "/home/user", "", "claude", "herdr", "dev", cwd, "box",
		proto.ModeBypass, "full", always, &cwd, &workspace, false, nil); err != nil {
		t.Fatalf("matching machines refused without resolved workspace: %v", err)
	}
}
