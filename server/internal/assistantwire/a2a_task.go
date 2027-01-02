package assistantwire

import (
	"encoding/json"
	"time"
)

// A2ARow stores a task's bounded event history and delivery state as one atomic revision.
type A2ARow struct {
	ID, Owner, Request, Context  string
	TargetMachine, TargetSession string
	SourceMachine, SourceSession string
	State                        string
	Revision                     int64
	Body                         json.RawMessage
	Created                      time.Time
}

// A2AParticipant preserves the owner and target halves of the participant
// filter used by A2AList. No message body crosses this lookup.
type A2AParticipant struct{ Owner, Machine, Session string }

// A2AEndpoint is one A2A task participant. An empty source has no session identity.
type A2AEndpoint = struct {
	Machine string `json:"machine_id"`
	Session string `json:"session_id"`
}

// A2AEvent is one entry in a task's append-only history.
// The exported aliases share the original a2aEvent and a2aTaskView records
// between the persisted task, the tool response and the group executor.
type A2AEvent = a2aEvent

type a2aEvent struct {
	// Seq is the position in the task's append-only conversation.
	Seq            int       `json:"seq"`
	ID             string    `json:"message_id"`
	Kind           string    `json:"kind"`
	Text           string    `json:"text,omitempty"`
	State          string    `json:"state,omitempty"`
	At             time.Time `json:"at"`
	Delivery       string    `json:"delivery,omitempty"`
	Attempted      time.Time `json:"attempted,omitzero"`
	WaitingSince   time.Time `json:"waiting_since,omitzero"`
	DeliveryReason string    `json:"delivery_reason,omitempty"`
}

// A2ATaskView is the structured projection shared by the A2A tools and group executor.
type A2ATaskView = a2aTaskView

type a2aTaskView struct {
	ID              string             `json:"task_id"`
	Context         string             `json:"context_id"`
	Source          A2AEndpoint        `json:"source"`
	Target          A2AEndpoint        `json:"target"`
	State           string             `json:"state"`
	Queued          bool               `json:"queued,omitempty"`
	Priority        string             `json:"priority,omitempty"`
	OwnerAuthorized bool               `json:"owner_authorized,omitempty"`
	Interrupt       bool               `json:"interrupt,omitempty"`
	QueueAlerted    bool               `json:"queue_alerted,omitempty"`
	Events          []A2AEvent         `json:"events"`
	Disconnected    bool               `json:"target_disconnected,omitempty"`
	WaitingSince    time.Time          `json:"waiting_since,omitzero"`
	WaitingSeconds  int64              `json:"waiting_seconds,omitempty"`
	WaitingReason   string             `json:"waiting_reason,omitempty"`
	Notices         []LaunchNoticeWire `json:"notices,omitempty"`
	LaunchNote      string             `json:"launch_note,omitempty"`
	Capability      string             `json:"capability,omitempty"`
	PermissionMode  string             `json:"permission_mode,omitempty"`
}
