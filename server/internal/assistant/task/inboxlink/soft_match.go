package inboxlink

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Planned is the task-plan facts that inbox matching reads. The assistant root converts its own plan type to this
// value, so the linker never imports the root's task model. Fields stay private: the plan leaves through Plan.
type Planned struct {
	plan      Plan
	optOut    bool
	continues string
}

// NewPlanned binds a task's link identity to its explicit opt-out and continuation facts.
func NewPlanned(plan Plan, optOut bool, continues string) Planned {
	return Planned{plan: plan, optOut: optOut, continues: continues}
}

// MayInfer reports whether the task asked for an automatic source match at all. An explicit item, a continuation or
// an opt-out keeps the task on its named source and skips the Inbox read.
func (t Planned) MayInfer() bool {
	return !t.optOut && t.plan.item == "" && t.continues == ""
}

// NeedsRefresh reports whether the task carries an inferred match that a delayed start must recheck. An explicitly
// named item has no match version and needs no configuration read or refresh.
func (t Planned) NeedsRefresh() bool { return t.plan.match != "" }

// Match proposes a reversible item link for a planned task. It returns the resulting Plan, whose item, handoff,
// version and candidates the root stores on the task.
func (l *Linker) Match(machine, conversation string, t Planned,
	visibility *assistantwire.InboxVisibilityConfig, now time.Time) (Plan, error) {
	return l.Infer(machine, conversation, t.plan, visibility, now)
}

// RefreshMatch rechecks an inferred link before a delayed start. An explicitly named item has no inferred match and
// needs no refresh.
func (l *Linker) RefreshMatch(t Planned, visibility *assistantwire.InboxVisibilityConfig) error {
	if t.plan.match == "" {
		return nil
	}
	return l.Refresh(t.plan, visibility)
}
