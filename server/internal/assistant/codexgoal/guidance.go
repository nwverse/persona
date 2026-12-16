package codexgoal

import "strings"

// PausedGoalWakeGuidance is the one-line protocol note appended to a wake that reaches a Codex goal
// still paused by the owner. It is English model-facing protocol text, like the wake wrapper itself.
const PausedGoalWakeGuidance = "Note: the Codex thread goal is paused, but a paused goal does not pause the task or cancel this message: continue the assigned work from its current state unless the owner explicitly asked to stop."

// AppendPausedGoalWakeGuidance adds the note idempotently so a retried/second send never duplicates it.
func AppendPausedGoalWakeGuidance(text string) string {
	if strings.Contains(text, PausedGoalWakeGuidance) {
		return text
	}
	return strings.TrimRight(text, "\n") + "\n" + PausedGoalWakeGuidance
}
