package capability

import "github.com/nwverse/persona/server/internal/domainkit/defect"

// Decide settles the card ix that a session at level raises, from the level alone (section 3.2.3). Inspecting, reading
// the network and reporting are within every level: they are allowed and never become a card. Leaving plan mode for a
// plan that only reads is allowed past a read-only level. A write or leaving plan mode at a read-only level is refused with its reason, and never becomes a card or climbs a chain either. Anything
// else (a write a workspace session asks, a question, a tool that acts) is deferred to the card's route. Decide never
// allows what could change anything. The zero Level or Interaction is a defect.
func Decide(level Level, ix Interaction) Verdict {
	level.known("capability.Decide")
	if ix.interaction == 0 {
		defect.Raise("capability.Decide", "the zero Interaction")
	}
	switch ix {
	case InteractionInspect(), InteractionNetRead(), InteractionReport():
		return verdictAllow{}
	case InteractionWrite():
		if level == LevelReadonly() {
			return verdictDeny{reason: reasonReadonlyWrite()}
		}
	case InteractionLeavePlan(), InteractionLeaveReadonlyPlan():
		if level == LevelReadonly() {
			return verdictDeny{reason: reasonReadonlyPlanExit()}
		}
		if ix == InteractionLeaveReadonlyPlan() {
			return verdictAllow{}
		}
	}
	return verdictDefer{}
}
