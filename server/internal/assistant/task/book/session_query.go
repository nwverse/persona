package book

import (
	"cmp"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/freshness"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

const OwnerResponseNotAsked = "not_what_i_asked"

// SessionBinding is the active session-to-task binding and the parent conversation to report.
type SessionBinding struct {
	ID     string
	Parent string
	Active bool
}

// NewSessionBinding projects one session binding and its row-derived parent.
func NewSessionBinding(id string, active bool, row *Todo) SessionBinding {
	out := SessionBinding{ID: id, Active: active}
	if row != nil {
		supervisor := ""
		if row.Supervision != nil {
			supervisor = row.Supervision.Supervisor
		}
		out.Parent = cmp.Or(supervisor, row.Origin)
	}
	return out
}

// OpenTask reports whether row exists and has not completed.
func OpenTask(row *Todo) bool {
	return row != nil && row.DoneAt == nil
}

// OpenParked reports whether the open row is currently parked.
func OpenParked(row *Todo) bool {
	return row != nil && row.DoneAt == nil && row.Supervision.Parking() != nil
}

// OwnerHeld reports whether the ledger's latest review held follow-ups after an owner rejection.
func OwnerHeld(v *Supervision) bool {
	if v == nil || len(v.Reviews) == 0 {
		return false
	}
	r := v.Reviews[len(v.Reviews)-1]
	return r.OwnerResponse == OwnerResponseNotAsked && !r.HoldReleased
}

// CopyTodo returns the snapshot used by root readers and mutation paths.
func CopyTodo(t *Todo) Todo {
	if t == nil {
		return Todo{}
	}
	out := *t
	out.WaitState = OwnCopy(t.WaitState)
	if t.Phase.Valid() {
		switch {
		case t.DoneAt != nil:
			out.Phase, out.WaitState = assistantwire.TaskPhaseDone, nil
		case t.ReopenedAt != nil && t.RuntimeAt.Before(*t.ReopenedAt):
			out.Phase, out.WaitState = assistantwire.TaskPhaseWorking, nil
		}
	}
	if t.PlanPending && t.DoneAt == nil && !t.StageVerified && taskview.StageIndex(t.Stage) <= taskview.StageIndex("develop") {
		out.Stage = "plan"
	}
	out.DoneAt = OwnCopy(t.DoneAt)
	out.ReopenedAt = OwnCopy(t.ReopenedAt)
	out.CancelledAt = OwnCopy(t.CancelledAt)
	out.RestoredAt = OwnCopy(t.RestoredAt)
	out.SomedayUntil = OwnCopy(t.SomedayUntil)
	out.Spaces = make([]TodoSpace, len(t.Spaces))
	copy(out.Spaces, t.Spaces)
	out.After = slices.Clone(t.After)
	out.Images = slices.Clone(t.Images)
	out.Agents = make([]TodoAgent, len(t.Agents))
	for i, a := range t.Agents {
		out.Agents[i] = a
		out.Agents[i].ReleasedAt = OwnCopy(a.ReleasedAt)
		out.Agents[i].DismissedAt = OwnCopy(a.DismissedAt)
	}
	out.CriterionObservations = slices.Clone(t.CriterionObservations)
	out.Supervision = t.Supervision.Clone()
	if t.RolePipeline != nil {
		summary := *t.RolePipeline
		summary.Stages = slices.Clone(t.RolePipeline.Stages)
		summary.LastSwap = OwnCopy(t.RolePipeline.LastSwap)
		out.RolePipeline = &summary
	}
	out.Thread = OwnCopy(t.Thread)
	out.Source = OwnCopy(t.Source)
	out.ExternalRun = freshness.CloneExternalRun(t.ExternalRun)
	out.Responsible = todolist.CloneResponsible(t.Responsible)
	return out
}
