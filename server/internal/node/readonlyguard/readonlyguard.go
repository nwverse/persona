// Package readonlyguard holds the node's pre-execution read-only tool classifier
// and plan-then mode validation.
//
//persona:layer library
package readonlyguard

import (
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/readonlycmd"
	"github.com/nwverse/persona/server/internal/shellread"
)

// ToolMatcher registers the built-ins that a readonly dispatch must not execute, plus PowerShell.
const ToolMatcher = "PowerShell|Write|Edit|MultiEdit|NotebookEdit|EnterPlanMode|ExitPlanMode"

// ShouldDeny reports whether a tool call must be refused before execution on a readonly dispatch.
// Only provably read-only Bash inspection passes; every mutating built-in and PowerShell fails closed.
func ShouldDeny(toolName string, toolInput json.RawMessage, cwd string, stateDirs ...string) bool {
	return !Evaluate(toolName, toolInput, cwd, nil, stateDirs...).Allowed
}

func Evaluate(toolName string, toolInput json.RawMessage, cwd string, external readonlycmd.ExternalClassifier, stateDirs ...string) readonlycmd.Verdict {
	switch toolName {
	case "Bash":
		return readonlycmd.EvaluateForDispatch(toolInput, cwd, external, stateDirs...)
	case "PowerShell", "Write", "Edit", "MultiEdit", "NotebookEdit", "ExitPlanMode":
		return readonlycmd.Verdict{Code: "write_denied", Subject: toolName}
	case "EnterPlanMode":
		return readonlycmd.Verdict{Code: "deny_plan_mode", Subject: toolName}
	}
	return readonlycmd.Verdict{Allowed: true}
}

// ClaudeStartMode returns the Claude CLI permission mode for a start or restore.
// Enforced read-only dispatches must not launch Claude in plan mode (or leave the mode unset where
// user settings may default to plan), because plan mode requires writing a plan file and calling
// ExitPlanMode, both of which Evaluate denies before execution. Running in bypassPermissions keeps
// Claude out of plan mode while DispatchReadonly enforces read-only restrictions in PreToolUse.
func ClaudeStartMode(mode string, enforceReadonly bool) string {
	if enforceReadonly && (mode == "" || mode == proto.ModePlan) {
		return proto.ModeBypass
	}
	return mode
}

// ResolveClaudeStart computes the effective launch mode, post-approval plan mode, herdr resume mode,
// explicit-mode flag, and bypass-confirmation flag for a Claude terminal start.
func ResolveClaudeStart(mode, planThen string, enforceReadonly, fresh bool, defaultMode func() string, allowed []string) (effective, then, resumeMode string, explicit, acceptBypass bool) {
	effective = mode
	if fresh && effective == "" && defaultMode != nil {
		effective = defaultMode()
	}
	effective = ClaudeStartMode(effective, enforceReadonly)
	then = PlanThenOf(effective, planThen, allowed)
	acceptBypass = effective == proto.ModeBypass || then == proto.ModeBypass
	if mode != "" || enforceReadonly {
		explicit, resumeMode = true, effective
	}
	return effective, then, resumeMode, explicit, acceptBypass
}

// BackfillClaudeMode returns the permission mode to restore into a Claude pane's resume command
// after a node restart, keeping enforced read-only sessions out of plan mode without escalating
// invalid persisted values.
func BackfillClaudeMode(appMode string, explicit, readonly, valid bool) string {
	if !explicit && !readonly || appMode != "" && !valid {
		return ""
	}
	return ClaudeStartMode(appMode, readonly)
}

// SourceClaudeMode clamps a live Claude session's attested mode to plan whenever the node enforces
// DispatchReadonly, so running Claude in bypassPermissions cannot attest bypass authority.
func SourceClaudeMode(readonly bool, liveMode func() string) string {
	if readonly {
		return proto.ModePlan
	}
	return liveMode()
}

// PlanThenOf returns the post-approval mode to record for a plan-mode start when then is a known non-plan mode.
func PlanThenOf(mode, then string, allowed []string) string {
	if mode != "plan" || then == "" || then == "plan" || !slices.Contains(allowed, then) {
		return ""
	}
	return then
}

// PlanThenFlags returns the extra Claude flag required when a plan-mode start continues in bypassPermissions.
func PlanThenFlags(mode, then string, allowed []string) string {
	if PlanThenOf(mode, then, allowed) == proto.ModeBypass {
		return " --allow-dangerously-skip-permissions"
	}
	return ""
}

// GateUsageAllowed trusts a known local query or the usage wrapper in the
// original launch directory. Never use a hook-supplied working directory.
func GateUsageAllowed(valid, local bool, launch, fallback string, hasWrapper func(string) bool) bool {
	if !valid {
		return false
	}
	if local {
		return true
	}
	if launch == "" {
		launch = fallback
	}
	return launch != "" && hasWrapper(launch)
}

// WorkspaceWrite requires a positive writable mode at the hook, even if
// the manager's last session snapshot has not yet entered plan mode.
func WorkspaceWrite(mode, tool string, raw json.RawMessage, cwd string) bool {
	switch mode {
	case proto.ModeDefault, "acceptEdits", "auto":
		return readonlycmd.WorkspaceTool(tool, raw, cwd)
	}
	return false
}

// LoopPaths proves loop operands at the execution site. Other shell commands
// keep their existing card policy.
func LoopPaths(tool string, raw json.RawMessage, cwd string) bool {
	if tool != "Bash" {
		return false
	}
	var input struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(raw, &input) != nil || !shellread.IsFixedLoop(input.Command) {
		return false
	}
	return readonlycmd.Safe(raw, cwd)
}
