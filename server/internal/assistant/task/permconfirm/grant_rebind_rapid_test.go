package permconfirm

import (
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func rapidGrant(t *rapid.T, tag string) db.TodoDecisionRow {
	return db.TodoDecisionRow{
		ID:                 "dec-" + rapid.SampledFrom([]string{"1", "2", "3"}).Draw(t, tag+"_id"),
		ExecutionMode:      rapid.SampledFrom([]string{proto.ModeDefault, "acceptEdits", "auto", proto.ModeBypass}).Draw(t, tag+"_mode"),
		ExecutionWorkspace: rapid.SampledFrom([]string{"/code/app", "/home/user/app", "/code/other"}).Draw(t, tag+"_workspace"),
		ExecutionRole:      rapid.SampledFrom([]string{"", "dev", "review"}).Draw(t, tag+"_role"),
		ExecutionLauncher:  rapid.SampledFrom([]string{"claude", "codex", "cc-wrap"}).Draw(t, tag+"_launcher"),
		ExecutionHost:      rapid.SampledFrom([]string{"herdr", "orca", ""}).Draw(t, tag+"_host"),
		ExecutionAgent:     rapid.SampledFrom([]string{"claude", "codex"}).Draw(t, tag+"_agent"),
		SourceMachine:      rapid.SampledFrom([]string{"box", "mac"}).Draw(t, tag+"_machine"),
	}
}

// A read-only role grant can rebind its role and an isolated workspace, but never its machine, launcher, host,
// agent, mode or capability. A non-read-only grant stays pinned to every recorded target field.
func TestRapidExecutionGrantRebindStaysFailClosed(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		grant := rapidGrant(t, "grant")
		readonlyGrant := rapid.Bool().Draw(t, "readonly_grant")
		isolated := rapid.Bool().Draw(t, "isolated")
		tier := rapid.SampledFrom([]string{"", "dev", "review", "other"}).Draw(t, "tier")
		launcher := rapid.SampledFrom([]string{"", "claude", "codex", "cc-wrap"}).Draw(t, "launcher")
		host := rapid.SampledFrom([]string{"", "herdr", "orca"}).Draw(t, "host")
		cwd := rapid.SampledFrom([]string{"/code/app", "/home/user/app", "/code/other", "/tmp/elsewhere"}).Draw(t, "cwd")
		runDir := rapid.SampledFrom([]string{"/code/app", "/home/user/app", "/code/other", "/tmp/elsewhere"}).Draw(t, "run_dir")
		sameMachine := rapid.Bool().Draw(t, "same_machine")
		hasMachine := rapid.Bool().Draw(t, "has_machine")
		permission := rapid.SampledFrom([]string{"", proto.ModeDefault, "acceptEdits", "auto", proto.ModeBypass}).Draw(t, "permission")
		capability := rapid.SampledFrom([]string{"", "workspace", "full", "readonly"}).Draw(t, "capability")
		wsNonNone := rapid.Bool().Draw(t, "ws_non_none")
		wsExisting := rapid.Bool().Draw(t, "ws_existing")
		wsPath := rapid.SampledFrom([]string{"", "/code/app", "/home/user/app", "/code/other", "/tmp/elsewhere"}).Draw(t, "ws_path")

		err := ValidateExecutionGrant(grant, launcher, host, tier, cwd, runDir, sameMachine, hasMachine, permission, capability,
			wsNonNone, wsExisting, wsPath, readonlyGrant, isolated)
		roleOK := tier == "" || tier == grant.ExecutionRole || readonlyGrant
		workspaceRebound := isolated && (readonlyGrant || cwd != grant.ExecutionWorkspace || runDir != grant.ExecutionWorkspace)
		workspaceOK := workspaceRebound || cwd == grant.ExecutionWorkspace && runDir == grant.ExecutionWorkspace
		wsOK := workspaceRebound || !wsNonNone || wsExisting && wsPath == grant.ExecutionWorkspace
		wantOK := grant.ExecutionWorkspace != "" && strings.HasPrefix(grant.ExecutionWorkspace, "/") &&
			grant.ExecutionLauncher != "" && grant.ExecutionAgent != "" &&
			(launcher == "" || launcher == grant.ExecutionLauncher) &&
			(host == "" || host == grant.ExecutionHost) && roleOK && workspaceOK &&
			(!hasMachine || sameMachine) &&
			(permission == "" || permission == grant.ExecutionMode) &&
			(capability == "" || capability == dispatchcap.ModeRequiredCeiling(grant.ExecutionMode)) && wsOK
		if (err == nil) != wantOK {
			t.Fatalf("ValidateExecutionGrant(%+v, readonly=%v isolated=%v tier=%q launcher=%q host=%q cwd=%q run=%q sameMachine=%v hasMachine=%v perm=%q cap=%q ws=%v/%v/%q) = %v, want ok=%v",
				grant, readonlyGrant, isolated, tier, launcher, host, cwd, runDir, sameMachine, hasMachine, permission, capability,
				wsNonNone, wsExisting, wsPath, err, wantOK)
		}
		if err != nil && !errors.Is(err, ErrExecutionPermissionChanged) {
			t.Fatalf("unexpected error kind: %v", err)
		}
	})
}

// A read-only grant never starts the read-only role or a read-only launch; switching to a writable role is allowed
// only for such a grant and every other start field stays pinned.
func TestRapidExecutionStartRoleRebindStaysFailClosed(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		grant := rapidGrant(t, "grant")
		grantOK := rapid.Bool().Draw(t, "grant_ok")
		readonlyGrant := rapid.Bool().Draw(t, "readonly_grant")
		readonly := rapid.Bool().Draw(t, "readonly")
		permission := rapid.SampledFrom([]string{proto.ModeDefault, "acceptEdits", "auto", proto.ModeBypass}).Draw(t, "permission")
		machineID := rapid.SampledFrom([]string{"box", "mac"}).Draw(t, "machine_id")
		taskMachine := rapid.SampledFrom([]string{"box", "mac"}).Draw(t, "task_machine")
		execDecisionID := rapid.SampledFrom([]string{grant.ID, "dec-other"}).Draw(t, "exec_decision")
		preset := rapid.SampledFrom([]string{"", "dev", "review"}).Draw(t, "preset")
		launcher := rapid.SampledFrom([]string{"claude", "codex", "cc-wrap"}).Draw(t, "launcher")
		host := rapid.SampledFrom([]string{"herdr", "orca", ""}).Draw(t, "host")
		agent := rapid.SampledFrom([]string{"claude", "codex"}).Draw(t, "agent")
		capability := rapid.SampledFrom([]string{"workspace", "full", "readonly", ""}).Draw(t, "capability")
		legacyMode := rapid.SampledFrom([]string{proto.ModeDefault, "acceptEdits", "auto", proto.ModeBypass}).Draw(t, "legacy_mode")
		launch := assistantwire.ResolvedLaunchWire{Preset: preset, LegacyLauncher: launcher, Host: host, Capability: capability, LegacyMode: legacyMode}
		fit := models.StartAgent{Agent: agent, Snapshot: agent, Source: "zshrc"}
		machineEngine := rapid.SampledFrom([]string{"", "herdr", "orca"}).Draw(t, "machine_engine")

		err := ValidateExecutionStart(readonly, permission, machineID, machineEngine, taskMachine, execDecisionID, launch, fit, grant, grantOK, readonlyGrant)
		supported := SupportsConfirmedMode(machineEngine, launch, fit, permission)
		wantOK := supported && !readonly && machineID == taskMachine && capability != "readonly" && legacyMode == permission &&
			grantOK && grant.ID == execDecisionID && grant.ExecutionMode == permission &&
			(readonlyGrant || grant.ExecutionRole == preset) &&
			grant.ExecutionLauncher == firstNonEmpty(launcher, launch.Runtime) && grant.ExecutionAgent == agent &&
			grant.ExecutionHost == firstNonEmpty(host, machineEngine)
		if (err == nil) != wantOK {
			t.Fatalf("ValidateExecutionStart(readonly=%v perm=%q launch=%+v grant=%+v ok=%v readonlyGrant=%v) = %v, want ok=%v",
				readonly, permission, launch, grant, grantOK, readonlyGrant, err, wantOK)
		}
		if err != nil && !errors.Is(err, ErrExecutionPermissionChanged) {
			t.Fatalf("unexpected error kind: %v", err)
		}
	})
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func rapidGrantForWorkspace(t *rapid.T) db.TodoDecisionRow {
	return db.TodoDecisionRow{
		ID:                 "dec-ws",
		SourceMachine:      rapid.SampledFrom([]string{"", "box", "mac"}).Draw(t, "grant_machine"),
		ExecutionMode:      rapid.SampledFrom([]string{proto.ModeDefault, "acceptEdits", "auto", proto.ModeBypass}).Draw(t, "grant_mode"),
		ExecutionWorkspace: rapid.SampledFrom([]string{"", "code/app", "/code/app", "/code/other"}).Draw(t, "grant_workspace"),
		ExecutionRole:      rapid.SampledFrom([]string{"", "dev", "review"}).Draw(t, "grant_role"),
		ExecutionLauncher:  rapid.SampledFrom([]string{"", "claude", "codex"}).Draw(t, "grant_launcher"),
		ExecutionHost:      rapid.SampledFrom([]string{"", "herdr", "orca"}).Draw(t, "grant_host"),
		ExecutionAgent:     rapid.SampledFrom([]string{"", "claude", "codex"}).Draw(t, "grant_agent"),
	}
}

func rapidResolvedForGrant(t *rapid.T, grant db.TodoDecisionRow) *assistantwire.TaskWorkspaceResolved {
	if rapid.Bool().Draw(t, "resolved_nil") {
		return nil
	}
	machine := rapid.SampledFrom([]string{"", grant.SourceMachine, grant.SourceMachine + "-renamed", "box", "mac", "box-renamed", "mac-renamed"}).Draw(t, "resolved_machine")
	path := rapid.SampledFrom([]string{"", "relative/path", grant.ExecutionWorkspace, "/code/app", "/wt/app/todo_1"}).Draw(t, "resolved_path")
	return &assistantwire.TaskWorkspaceResolved{Machine: machine, Path: path}
}

func rapidMachineAlias(a, b string) bool {
	return a != "" && b != "" && strings.TrimSuffix(a, "-renamed") == strings.TrimSuffix(b, "-renamed")
}

func rapidAdmittedMachinesOK(grantMachine, resolvedMachine string, aliasMachines bool) bool {
	if grantMachine == "" && resolvedMachine == "" {
		return true
	}
	if grantMachine == "" || resolvedMachine == "" {
		return false
	}
	if aliasMachines {
		return strings.TrimSuffix(grantMachine, "-renamed") == strings.TrimSuffix(resolvedMachine, "-renamed")
	}
	return grantMachine == resolvedMachine
}

func admittedWorkspaceOracle(grant db.TodoDecisionRow, confirmation *assistantwire.TaskPermissionPreview, resolved *assistantwire.TaskWorkspaceResolved, execDecisionID string, grantOK, readonlyGrant, isolated, aliasMachines bool) bool {
	if execDecisionID == "" && confirmation == nil {
		return true
	}
	if resolved == nil || !proto.NodeAbs(resolved.Path) {
		return false
	}
	if execDecisionID != "" {
		if !grantOK || grant.ExecutionWorkspace == "" || !proto.NodeAbs(grant.ExecutionWorkspace) {
			return false
		}
		if (grant.SourceMachine != "" || resolved.Machine != "") &&
			!rapidAdmittedMachinesOK(grant.SourceMachine, resolved.Machine, aliasMachines) {
			return false
		}
		rebind := readonlyGrant && isolated
		if !rebind && resolved.Path != grant.ExecutionWorkspace {
			return false
		}
		target := grant.ExecutionWorkspace
		if rebind {
			target = resolved.Path
		}
		if confirmation != nil && confirmation.Workspace != "" && confirmation.Workspace != target {
			return false
		}
		return true
	}
	return confirmation != nil && confirmation.Workspace != "" && proto.NodeAbs(confirmation.Workspace) && resolved.Path == confirmation.Workspace
}

// CheckAdmittedWorkspace permits only the exact grant workspace, or an absolute isolated workspace on the same machine
// for a legacy read-only grant. Every invalid path, machine, grant or confirmation combination fails closed.
func TestRapidCheckAdmittedWorkspaceStaysFailClosed(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		grant := rapidGrantForWorkspace(t)
		resolved := rapidResolvedForGrant(t, grant)
		execDecisionID := rapid.SampledFrom([]string{"", grant.ID}).Draw(t, "exec_decision")
		grantOK := rapid.Bool().Draw(t, "grant_ok")
		readonlyGrant := rapid.Bool().Draw(t, "readonly_grant")
		isolated := rapid.Bool().Draw(t, "isolated")
		aliasMachines := rapid.Bool().Draw(t, "alias_machines")
		var sameMachines func(string, string) bool
		if aliasMachines {
			sameMachines = rapidMachineAlias
		}
		var confirmation *assistantwire.TaskPermissionPreview
		if rapid.Bool().Draw(t, "has_confirmation") {
			resolvedPath := ""
			if resolved != nil {
				resolvedPath = resolved.Path
			}
			confirmation = &assistantwire.TaskPermissionPreview{Workspace: rapid.SampledFrom([]string{"", resolvedPath, grant.ExecutionWorkspace, "/code/app", "/code/other", "relative/path"}).Draw(t, "confirmation_workspace"), Effective: proto.ModeBypass}
		}

		err := CheckAdmittedWorkspace(execDecisionID, confirmation, resolved, grant, grantOK, readonlyGrant, isolated, sameMachines)
		wantOK := admittedWorkspaceOracle(grant, confirmation, resolved, execDecisionID, grantOK, readonlyGrant, isolated, aliasMachines)
		if (err == nil) != wantOK {
			t.Fatalf("CheckAdmittedWorkspace(grant=%+v decision=%q confirmation=%+v resolved=%+v grantOK=%v readonly=%v isolated=%v alias=%v) = %v, want ok=%v",
				grant, execDecisionID, confirmation, resolved, grantOK, readonlyGrant, isolated, aliasMachines, err, wantOK)
		}
		if err != nil && !errors.Is(err, ErrExecutionPermissionChanged) {
			t.Fatalf("unexpected error kind: %v", err)
		}
	})
}

func validateExecutionGrantOracle(grant db.TodoDecisionRow, launcher, host, tier, cwd, runDir string, sameMachine, hasMachine bool, permission, capability string, wsNonNone, wsExisting bool, wsPath string, readonlyGrant, isolated bool) bool {
	roleOK := tier == "" || tier == grant.ExecutionRole || readonlyGrant
	workspaceRebound := isolated && (readonlyGrant || cwd != grant.ExecutionWorkspace || runDir != grant.ExecutionWorkspace)
	workspaceOK := workspaceRebound || cwd == grant.ExecutionWorkspace && runDir == grant.ExecutionWorkspace
	wsOK := workspaceRebound || !wsNonNone || wsExisting && wsPath == grant.ExecutionWorkspace
	return grant.ExecutionWorkspace != "" && strings.HasPrefix(grant.ExecutionWorkspace, "/") &&
		grant.ExecutionLauncher != "" && grant.ExecutionAgent != "" &&
		(launcher == "" || launcher == grant.ExecutionLauncher) &&
		(host == "" || host == grant.ExecutionHost) && roleOK && workspaceOK &&
		(!hasMachine || sameMachine) &&
		(permission == "" || permission == grant.ExecutionMode) &&
		(capability == "" || capability == dispatchcap.ModeRequiredCeiling(grant.ExecutionMode)) && wsOK
}

// BindWorkspace combines admission, legacy isolated read-only rebind and execution grant validation; randomized
// workspace modes, paths, machines, role, launcher, host, agent, permission and capability must stay fail-closed.
func TestRapidBindWorkspaceStaysFailClosed(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		grant := rapidGrantForWorkspace(t)
		resolved := rapidResolvedForGrant(t, grant)
		readonlyGrant := rapid.Bool().Draw(t, "readonly_grant")
		mode := rapid.SampledFrom([]string{"", assistantwire.WorkspaceModeNew, assistantwire.WorkspaceModeScratch, assistantwire.WorkspaceModeSpace, assistantwire.WorkspaceModeExisting, assistantwire.WorkspaceModeNone}).Draw(t, "mode")
		workspaceNil := mode == "" && rapid.Bool().Draw(t, "workspace_nil")
		existing := rapid.SampledFrom([]string{"", grant.ExecutionWorkspace, "/code/app", "/code/other", "relative/path"}).Draw(t, "existing")
		cwdIn := rapid.SampledFrom([]string{"", "relative/path", grant.ExecutionWorkspace, "/code/app", "/wt/app/todo_1"}).Draw(t, "cwd")
		runDir := rapid.SampledFrom([]string{"", "relative/path", grant.ExecutionWorkspace, "/code/app", "/wt/app/todo_1"}).Draw(t, "run_dir")
		launcher := rapid.SampledFrom([]string{"", "claude", "codex", "cc-wrap"}).Draw(t, "launcher")
		host := rapid.SampledFrom([]string{"", "herdr", "orca"}).Draw(t, "host")
		tier := rapid.SampledFrom([]string{"", "dev", "review", "other"}).Draw(t, "tier")
		machine := rapid.SampledFrom([]string{"", grant.SourceMachine, grant.SourceMachine + "-renamed", "box", "mac", "box-renamed", "mac-renamed"}).Draw(t, "machine")
		permission := rapid.SampledFrom([]string{"", proto.ModeDefault, "acceptEdits", "auto", proto.ModeBypass}).Draw(t, "permission")
		capability := rapid.SampledFrom([]string{"", "workspace", "full", "readonly"}).Draw(t, "capability")
		aliasMachines := rapid.Bool().Draw(t, "alias_machines")

		effectiveMode := mode
		var workspace *assistantwire.TaskWorkspace
		if !workspaceNil {
			workspace = &assistantwire.TaskWorkspace{Mode: mode, Existing: existing}
		} else {
			effectiveMode = assistantwire.WorkspaceModeNone
		}
		cwd := cwdIn
		same := func(a, b string) bool { return a == b }
		if aliasMachines {
			same = rapidMachineAlias
		}
		err := BindWorkspace(grant, "/home/user", "", launcher, host, tier, runDir, machine, permission, capability, same, &cwd, &workspace, readonlyGrant, resolved)

		isolated := effectiveMode == assistantwire.WorkspaceModeNew || effectiveMode == assistantwire.WorkspaceModeScratch || effectiveMode == assistantwire.WorkspaceModeSpace
		// Without a pre-resolved workspace BindWorkspace skips admission and is not admitted, so only the
		// execution grant check decides the pre-admission binding.
		admitted := false
		wantOK := true
		if resolved != nil {
			wantOK = admittedWorkspaceOracle(grant, nil, resolved, grant.ID, true, readonlyGrant, isolated, aliasMachines)
			admitted = isolated && resolved.Path == grant.ExecutionWorkspace
		}
		if wantOK {
			machineMatch := machine != "" && grant.SourceMachine != "" &&
				(aliasMachines && rapidMachineAlias(machine, grant.SourceMachine) ||
					!aliasMachines && machine == grant.SourceMachine)
			wantOK = validateExecutionGrantOracle(grant, launcher, host, tier, cwdIn, runDir,
				machineMatch, machine != "", permission, capability,
				effectiveMode != assistantwire.WorkspaceModeNone && !admitted, effectiveMode == assistantwire.WorkspaceModeExisting, existing,
				readonlyGrant, isolated)
		}
		if (err == nil) != wantOK {
			t.Fatalf("BindWorkspace(grant=%+v readonly=%v mode=%q nil=%v existing=%q cwd=%q run=%q launcher=%q host=%q tier=%q machine=%q perm=%q cap=%q resolved=%+v alias=%v) = %v, want ok=%v",
				grant, readonlyGrant, mode, workspaceNil, existing, cwdIn, runDir, launcher, host, tier, machine, permission, capability, resolved, aliasMachines, err, wantOK)
		}
		if err != nil && !errors.Is(err, ErrExecutionPermissionChanged) {
			t.Fatalf("unexpected error kind: %v", err)
		}
	})
}
