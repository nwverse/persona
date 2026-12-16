package codexgoal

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
