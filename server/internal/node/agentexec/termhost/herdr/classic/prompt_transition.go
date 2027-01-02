package classic

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
)

const (
	promptBeforeWait        = 3 * time.Second
	promptBeforePollInitial = 50 * time.Millisecond
	promptBeforePollMax     = 200 * time.Millisecond
)

// promptBeforeRetryable reports whether a pre-paste snapshot or lookup failure
// can transiently occur right after a classic start while herdr is still
// detecting the pane's agent. Permanent refusals (finished pane, dialog,
// pending launch, explicit non-startup status such as offline) fail at once.
func promptBeforeRetryable(before *herdr.Agent, err error) bool {
	if err != nil {
		return !errors.Is(err, errTerminalFinished) &&
			!errors.Is(err, context.Canceled) &&
			!errors.Is(err, context.DeadlineExceeded)
	}
	if before == nil || before.Agent == "" {
		return true
	}
	if before.LaunchPending || before.RestoreError != "" {
		return false
	}
	return before.AgentStatus == "" || before.AgentStatus == "unknown"
}

// A pending launch or unrecognized status cannot prove that Enter is safe.
func promptStateRefusal(a *herdr.Agent) string {
	if a == nil || a.Agent == "" {
		return "no_agent"
	}
	if a.AgentStatus == "blocked" {
		return "blocked"
	}
	if a.LaunchPending || a.RestoreError != "" {
		return "unavailable"
	}
	switch a.AgentStatus {
	case "idle", "working", "done":
		return ""
	default:
		return "unknown_status"
	}
}

func promptTransitionRefusal(before, after *herdr.Agent) string {
	if reason := promptStateRefusal(after); reason != "" {
		return "after_" + reason
	}
	if after.Agent != before.Agent {
		return "agent_changed"
	}
	// The first registration may complete during paste; an established identity
	// must never change or disappear before submit.
	if before.SessionID() != "" && after.SessionID() != before.SessionID() {
		return "session_changed"
	}
	return ""
}

// Only presence and equality metadata leave this boundary, never identifiers,
// prompt bytes, screen content, or error messages from the terminal.
func logPromptRefusal(logf func(string, ...any), reason string, before, after *herdr.Agent, started time.Time) {
	logPromptRefusalAt(logf, reason, before, after, started, time.Now())
}

func logPromptRefusalAt(logf func(string, ...any), reason string, before, after *herdr.Agent, started, now time.Time) {
	if logf == nil {
		return
	}
	var b, a herdr.Agent
	if before != nil {
		b = *before
	}
	if after != nil {
		a = *after
	}
	logf("classic_prompt_refused reason=%s agent_type_equal=%t before_session_present=%t after_session_present=%t session_equal=%t blocked=%t elapsed_ms=%d", reason,
		before != nil && after != nil && b.Agent == a.Agent,
		b.SessionID() != "", a.SessionID() != "", b.SessionID() == a.SessionID(),
		b.AgentStatus == "blocked" || a.AgentStatus == "blocked", max(now.Sub(started).Milliseconds(), 0))
}
