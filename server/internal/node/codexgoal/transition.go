package codexgoal

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// NormalizeStatus maps Codex's camel-case limited statuses onto the wire's snake-case set.
func NormalizeStatus(status string) string {
	switch status {
	case "usageLimited":
		return "usage_limited"
	case "budgetLimited":
		return "budget_limited"
	default:
		return status
	}
}

// DesiredTransition is the whole ownership rule. A resume requires pauseOwned; a pause never
// replaces a user's paused goal or a terminal/blocked/limited one.
func DesiredTransition(status string, waiting, pauseOwned bool) (action string, ok bool) {
	if waiting {
		if status == "active" {
			return "pause", true
		}
		return "", false
	}
	if pauseOwned && status == "paused" {
		return "resume", true
	}
	return "", false
}

// TextCode matches the stable English error shapes emitted by Codex app-server and host layers.
// The thread id may sit between "thread" and "not found".
func TextCode(lower string) assistantwire.GoalSyncErrorCode {
	switch {
	case strings.Contains(lower, "terminal finished"):
		return assistantwire.GoalSyncErrorTerminalFinished
	case strings.Contains(lower, "no goal exists"):
		return assistantwire.GoalSyncErrorNoGoal
	case strings.Contains(lower, "not found") && strings.Contains(lower, "thread"):
		return assistantwire.GoalSyncErrorThreadMissing
	default:
		return ""
	}
}
