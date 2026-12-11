package assistantwire

import (
	"github.com/nwverse/persona/server/internal/wireids"
	"time"
)

// TodoCondition describes the adverse premise, not the owner's answer. Exactly one threshold is required.
type TodoCondition struct {
	Kind        string            `json:"kind"`
	MachineID   wireids.MachineID `json:"machine_id"`
	Mount       string            `json:"mount"`
	Comparison  string            `json:"comparison"`
	FreeBytes   *int64            `json:"free_bytes,omitempty"`
	UsedPercent *float64          `json:"used_percent,omitempty"`
}

// TodoConditionBinding keeps the last conclusive sample ordered across sweeps and process restarts.
type TodoConditionBinding struct {
	TodoID     wireids.TodoID      `json:"todo_id"`
	Condition  TodoCondition       `json:"condition"`
	Generation int64               `json:"generation"`
	Revision   int64               `json:"revision"`
	State      string              `json:"state"`
	Armed      bool                `json:"armed"`
	Crossing   int64               `json:"crossing"`
	SampleAt   time.Time           `json:"sample_at"`
	CheckedAt  time.Time           `json:"checked_at"`
	ProposalID ReconcileProposalID `json:"proposal_id,omitempty"`
}

// TodoConditionBrief is the current, undismissed crossing shown in the existing decision digest.
type TodoConditionBrief struct {
	TodoID  wireids.TodoID `json:"todo_id"`
	Title   string         `json:"title"`
	Summary string         `json:"summary"`
}
