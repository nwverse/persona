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

// SessionWork returns the to-do session works for and the conversation or agent it reports to: the row's supervisor,
// else its origin. bound tells that the session has a binding at all.
func SessionWork(rows map[string]*Todo, active map[[2]string]string, machine, session string) (todoID, parent string, bound bool) {
	todoID, bound = active[[2]string{machine, session}]
	if row := rows[todoID]; row != nil {
		parent = row.Origin
		if row.Supervision != nil {
			parent = cmp.Or(row.Supervision.Supervisor, row.Origin)
		}
	}
	return todoID, parent, bound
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
	out.ApplyCompletion(OwnCopy(t.DoneAt), t.DoneBy, t.DoneReason, t.StartError)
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
		out.Stage = "plan" // approval is current, not a rollback of the stored forward-only stage
	}
	out.ReopenedAt = OwnCopy(t.ReopenedAt)
	out.CancelledAt = OwnCopy(t.CancelledAt)
	out.RestoredAt = OwnCopy(t.RestoredAt)
	out.SomedayUntil = OwnCopy(t.SomedayUntil)
	out.Spaces = make([]TodoSpace, len(t.Spaces))
	copy(out.Spaces, t.Spaces)
	out.After = slices.Clone(t.After)
	out.Images = slices.Clone(t.Images)
	out.Agents = copyAgents(t.Agents)
	out.CriterionObservations = slices.Clone(t.CriterionObservations)
	out.Supervision = t.Supervision.Clone() // callers may edit their copy; never the book's ledger (#36374)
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

func copyAgents(agents []TodoAgent) []TodoAgent {
	out := make([]TodoAgent, len(agents)) // never nil: an app reads [] for no agents
	copy(out, agents)
	for i := range out {
		out[i].ReleasedAt, out[i].DismissedAt = OwnCopy(out[i].ReleasedAt), OwnCopy(out[i].DismissedAt)
	}
	return out
}
