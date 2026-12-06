// Package dispatchcap holds the small pure policy and receipt formatting shared by the five dispatch entries
// (task_plan, a2a_send, agent_start, dispatch_start, task_spawn) so the unified capability closure has one
// vocabulary for the resolved level and the mode the child actually starts at. It never touches the database,
// the node or the clock; the root wiring gathers the facts and calls these functions.
//
//persona:layer library
package dispatchcap

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// EchoTask is Echo for a plan task's persisted resolved-launch snapshot and settled permission mode.
func EchoTask(resolved *assistantwire.ResolvedLaunchWire, permission string) string {
	capability := ""
	if resolved != nil {
		capability = resolved.Capability
	}
	return Echo(capability, permission)
}

// Echo renders the canonical capability level and the concrete node permission mode a dispatch receipt reports
// back to the calling conversation (X3/G20): the receipt must say what the child actually runs at, not only the
// entry's input. Empty values are omitted; when neither is known it returns "". The returned text is a compact
// suffix meant to be appended to an existing English receipt line, e.g. " [capability=readonly, permission_mode=plan]".
func Echo(capability, deliveredMode string) string {
	parts := make([]string, 0, 2)
	if c := strings.TrimSpace(capability); c != "" {
		parts = append(parts, "capability="+c)
	}
	if m := strings.TrimSpace(deliveredMode); m != "" {
		parts = append(parts, "permission_mode="+m)
	}
	if len(parts) == 0 {
		return ""
	}
	return " [" + strings.Join(parts, ", ") + "]"
}

// ExplicitModeNames are the fine-grained permission modes a caller may name explicitly. An explicit value from
// this set is the resolved authority and must not be absorbed into a launcher's allow-all default (X3).
var ExplicitModeNames = map[string]bool{
	"plan": true, "default": true, "acceptEdits": true, "auto": true,
	"dontAsk": true, "bypassPermissions": true,
}

// CallerNamedMode reports whether raw is a caller-explicit fine permission mode (trimmed, case-sensitive as the
// wire modes are). Empty or unknown text is not an explicit choice.
func CallerNamedMode(raw string) bool {
	return ExplicitModeNames[strings.TrimSpace(raw)]
}

// FailClosedReadonly is the policy the unified dispatch validation applies to a readonly intent on a runtime
// whose readonly enforcement is only prompt-level or absent: refuse the start with the resolver's
// readonly_unsupported alternatives instead of silently delivering a writable mode (G19). Strong-enforcing
// runtimes (Claude plan/sandbox, Codex sandbox) never reach this decision.
func FailClosedReadonly(promptOnlyOrUnsupported bool) bool {
	return promptOnlyOrUnsupported
}
