package nodekit

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// BoundaryDenyPayload formats the hookSpecificOutput JSON response for a PreToolUse or
// PermissionRequest boundary constraint denial.
func BoundaryDenyPayload(hookEvent, reason string) any {
	if hookEvent == "PermissionRequest" {
		return map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "PermissionRequest", "decision": map[string]any{"behavior": "deny", "message": reason}}}
	}
	return map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "PreToolUse", "permissionDecision": "deny", "permissionDecisionReason": reason}}
}

// OnePasswordReadTools lists read-only 1Password metadata tools allowed quietly for verified Agent sessions.
var OnePasswordReadTools = []string{"onepassword_vaults", "onepassword_search", "onepassword_item"}

// RuntimeBoundaryResolution converts a denied taskboundary evaluation into a runtime proto.Resolution.
func RuntimeBoundaryResolution(denied bool, reason string) (proto.Resolution, bool) {
	if !denied {
		return proto.Resolution{}, false
	}
	return proto.Resolution{Allow: proto.Bool(false), Reason: "boundary_constraint", Message: reason}, true
}

// StartResultSession extracts the started session from a session.start result when resultErr is nil.
func StartResultSession(result any, resultErr error) *proto.Session {
	if resultErr != nil {
		return nil
	}
	if out, ok := result.(*inputwire.StartReply); ok && out != nil {
		return out.Session
	}
	return nil
}

// AgyPlanModeAllowed checks whether mode is a valid non-plan ExitPlanMode target mode.
func AgyPlanModeAllowed(id, mode string, validModes []string, isGuest, inboxOrigin bool) bool {
	if id == "" || mode == "" || mode == proto.ModePlan {
		return false
	}
	valid := false
	for _, m := range validModes {
		if m == mode {
			valid = true
			break
		}
	}
	if !valid || isGuest {
		return false
	}
	return !inboxOrigin || (mode != "auto" && mode != proto.ModePlan)
}

// AgyPlanApprovedTransition checks whether applied matches requested (or an authorized auto->bypass fallback).
func AgyPlanApprovedTransition(requested, applied string, isGuest, inboxOrigin bool) (ok, degraded bool) {
	switch {
	case applied == requested:
		return true, false
	case requested == "auto" && applied == proto.ModeBypass:
		if isGuest || inboxOrigin {
			return false, false
		}
		return true, true
	default:
		return false, false
	}
}

// RuntimeReadonlyResolution converts a readonly verdict into a runtime proto.Resolution.
func RuntimeReadonlyResolution(ctx context.Context, isPlan, allowed bool, code, subject string) proto.Resolution {
	if isPlan {
		return proto.Resolution{Allow: proto.Bool(false), Reason: "gate_rule", Message: i18n.T(i18n.From(ctx), "node-dispatch-readonly.deny_plan_mode", i18n.Args{"subject": "ExitPlanMode"})}
	}
	if allowed {
		return proto.Resolution{Allow: proto.Bool(true)}
	}
	return proto.Resolution{Allow: proto.Bool(false), Reason: "gate_rule", Message: i18n.T(i18n.From(ctx), "node-dispatch-readonly."+code, i18n.Args{"subject": subject})}
}
