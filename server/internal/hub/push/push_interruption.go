package push

import (
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
)

// summaryInterruption is the interruption level of an assistant push (assistantwire.NotifyPush) the manager marked
// P2 itself: an informational summary arrives in Notification Center without lighting the screen. "" for every other
// push: the payload names none, and APNs delivers it as active, as before.
func summaryInterruption(policy Policy) string {
	if policy.Kind == assistantwire.NotifyPush && policy.Level == assistantwire.LevelP2 && !policy.DerivedLevel {
		return pushburst.InterruptionPassive
	}
	return ""
}

func withInterruption(payload map[string]any, level string) map[string]any {
	return pushburst.WithInterruption(payload, level)
}
