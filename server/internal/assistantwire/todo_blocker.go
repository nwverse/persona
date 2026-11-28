package assistantwire

import "github.com/nwverse/persona/server/internal/wireids"

// TodoBlockerID identifies one persisted blocker edge.
type TodoBlockerID string

// TodoBlockerTargetStatus is the lifecycle status of a resolved prerequisite to-do.
type TodoBlockerTargetStatus string

const (
	TodoBlockerTargetOpen      TodoBlockerTargetStatus = "open"
	TodoBlockerTargetDone      TodoBlockerTargetStatus = "done"
	TodoBlockerTargetCancelled TodoBlockerTargetStatus = "cancelled"
)

// TodoActiveBlocker is an active blocker edge on a to-do row under todos_v2.
type TodoActiveBlocker struct {
	ID           TodoBlockerID           `json:"id"`
	Kind         string                  `json:"kind"`
	TargetRef    string                  `json:"target_ref"`
	State        string                  `json:"state"`
	Attempts     int                     `json:"attempts,omitempty"`
	TargetTitle  string                  `json:"target_title,omitempty"`
	TargetStatus TodoBlockerTargetStatus `json:"target_status,omitempty"`
}

// TodoSharedBlocker groups two or more open to-dos waiting on the same target under todos_v2.
type TodoSharedBlocker struct {
	Key          string                  `json:"key"`
	Kind         string                  `json:"kind"`
	Label        string                  `json:"label"`
	URL          string                  `json:"url,omitempty"`
	TodoIDs      []wireids.TodoID        `json:"todo_ids"`
	Count        int                     `json:"count"`
	TargetTodoID wireids.TodoID          `json:"target_todo_id,omitempty"`
	TargetStatus TodoBlockerTargetStatus `json:"target_status,omitempty"`
}
