// Package readonlyguard holds the node's pre-execution read-only tool classifier
// and plan-then mode validation.
//
//persona:layer library
package readonlyguard

import (
	"cmp"
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/readonlycmd"
	"github.com/nwverse/persona/server/internal/shellread"
)

// ToolMatcher routes every tool call through PreToolUse once so readonly dispatches enforce
// default-deny before execution (built-ins, third-party MCPs, and future tools alike).
const ToolMatcher = "*"

// IsAllowedReadonlyBuiltin reports whether toolName is a known non-mutating Claude Code built-in
// that a readonly dispatch may run without command inspection.
func IsAllowedReadonlyBuiltin(toolName string) bool {
	switch toolName {
	case "Read", "Grep", "Glob", "LS", "NotebookRead", "WebFetch", "WebSearch", "ToolSearch", "AskUserQuestion":
		return true
	}
	return false
}

// AllowsWithoutState reports whether toolName is permitted on a readonly dispatch even before hub
// session state finishes loading (known read-only built-ins and Persona's own MCP tools, which
// enforce capability checks on the Persona MCP server and hub).
func AllowsWithoutState(toolName string) bool {
	if IsAllowedReadonlyBuiltin(toolName) {
		return true
	}
	_, personaMCP := compat.PersonaMCPTool(toolName)
	return personaMCP
}

// ShouldDeny reports whether a tool call must be refused before execution on a readonly dispatch.
// Only known read-only built-ins, Persona's own MCP tools, and provably read-only Bash inspection pass.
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
	if AllowsWithoutState(toolName) {
		return readonlycmd.Verdict{Allowed: true}
	}
	return readonlycmd.Verdict{Code: "deny_tool_not_readonly", Subject: cmp.Or(toolName, "unknown")}
}

// ResolveDispatchReadonly decides whether a PreToolUse hook must be enforced as a read-only
// dispatch, waiting for hub session state when the session is not yet cached and failing closed
// if state cannot be loaded for a non-allowlisted tool.
func ResolveDispatchReadonly(event, sid, tool string, reportOnly, reqReadonly bool, lookup func() (cwd string, readonly, found bool), await func() error) (cwd string, enforce, unavailable bool) {
	if event != "PreToolUse" || reportOnly {
		return "", false, false
	}
	var ro, ok bool
	if sid != "" {
		cwd, ro, ok = lookup()
	}
	if !ok && !reqReadonly && !AllowsWithoutState(tool) {
		if await() != nil {
			return "", false, true
		}
		if sid != "" {
			cwd, ro, ok = lookup()
		}
	}
	if !reqReadonly && (!ok || !ro) {
		return "", false, false
	}
	if reqReadonly && !ok && await() == nil && sid != "" {
		cwd, _, _ = lookup()
	}
	return cwd, true, false
}

// EvaluateDispatchReadonly combines state resolution and tool evaluation for a PreToolUse hook.
func EvaluateDispatchReadonly(event, sid, tool string, input json.RawMessage, cwd string, reportOnly, reqReadonly bool,
	lookup func() (stCwd string, readonly, found bool), await func() error,
	external readonlycmd.ExternalClassifier, stateDirs ...string) (verdict readonlycmd.Verdict, enforced bool) {
	stCwd, enforce, unavailable := ResolveDispatchReadonly(event, sid, tool, reportOnly, reqReadonly, lookup, await)
	if unavailable {
		return readonlycmd.Verdict{Code: "unavailable", Subject: cmp.Or(tool, "unknown")}, true
	}
	if !enforce {
		return readonlycmd.Verdict{Allowed: true}, false
	}
	return Evaluate(tool, input, cmp.Or(cwd, stCwd), external, stateDirs...), true
}

// SkipOrdinaryPreTool reports whether a non-readonly PreToolUse hook needs no further handling.
func SkipOrdinaryPreTool(event, tool string, isFileWrite, isCua bool) bool {
	return event == "PreToolUse" && tool != "Bash" && tool != "AskUserQuestion" && tool != "PowerShell" && !isFileWrite && !isCua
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
