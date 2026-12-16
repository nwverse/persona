package relaypriority

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Endpoint is one A2A task participant. An empty source has no session identity.
type Endpoint = struct {
	Machine string `json:"machine_id"`
	Session string `json:"session_id"`
}

// Event is one entry in a task’s append-only history.
type Event struct {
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

// TaskView is the structured projection shared by the A2A tools and group executor.
type TaskView struct {
	ID              string                           `json:"task_id"`
	Context         string                           `json:"context_id"`
	Source          Endpoint                         `json:"source"`
	Target          Endpoint                         `json:"target"`
	State           string                           `json:"state"`
	Queued          bool                             `json:"queued,omitempty"`
	Priority        string                           `json:"priority,omitempty"`
	OwnerAuthorized bool                             `json:"owner_authorized,omitempty"`
	Interrupt       bool                             `json:"interrupt,omitempty"`
	QueueAlerted    bool                             `json:"queue_alerted,omitempty"`
	Events          []Event                          `json:"events"`
	Disconnected    bool                             `json:"target_disconnected,omitempty"`
	WaitingSince    time.Time                        `json:"waiting_since,omitzero"`
	WaitingSeconds  int64                            `json:"waiting_seconds,omitempty"`
	WaitingReason   string                           `json:"waiting_reason,omitempty"`
	Notices         []assistantwire.LaunchNoticeWire `json:"notices,omitempty"`
	LaunchNote      string                           `json:"launch_note,omitempty"`
	Capability      string                           `json:"capability,omitempty"`
	PermissionMode  string                           `json:"permission_mode,omitempty"`
}

// SupersededBy checks whether a later exchange makes a queued report obsolete.
func (e Event) SupersededBy(later Event) bool {
	return e.Kind != "message" && A2ATerminal(later.State) ||
		e.Kind == "status" && (later.Kind == "message" && e.State == "input_required" ||
			(later.State == "input_required" || later.Kind == "message") && (e.State == "auth_required" || e.State == "working"))
}

// LastRequest returns the most recent message, regardless of later notices.
func LastRequest(events []Event) *Event {
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Kind == "message" {
			return &events[i]
		}
	}
	return nil
}

// SetWaiting includes the waiting reason of the last request still in the queue.
func (out *TaskView) SetWaiting(now time.Time) {
	e := LastRequest(out.Events)
	if A2ATerminal(out.State) || e == nil || e.Delivery != A2AQueued {
		return
	}
	out.WaitingSince, out.WaitingReason = e.At, WaitingReason(e.DeliveryReason)
	if out.State == A2AQueued {
		out.WaitingReason = "Waiting behind an earlier task in the receiving session's FIFO."
		if e.DeliveryReason != "" {
			out.WaitingReason += " " + e.DeliveryReason
		}
	}
	out.WaitingSeconds = max(0, int64(now.Sub(e.At).Seconds()))
}

// WithEvent assigns the next sequence number and retires stale notices.
func WithEvent(events []Event, e Event, at time.Time) []Event {
	e.Seq, e.At = len(events)+1, at
	// A question replaces the waiting/resumed notices from the same exchange.
	// Otherwise a busy sender can answer it while those notices block the answer in the FIFO.
	if A2ATerminal(e.State) || e.State == "input_required" || e.Kind == "message" {
		for i := range events {
			old := &events[i]
			if old.Delivery == A2AQueued && old.SupersededBy(e) {
				old.Delivery = "discarded"
			}
		}
	}
	return append(events, e)
}

// EarlierPending keeps an acknowledgment behind earlier pending events.
func EarlierPending(events []Event, i int) bool {
	for j := 0; j < i && j < len(events); j++ {
		if d := events[j].Delivery; d == A2AQueued || d == A2ASending {
			return true
		}
	}
	return false
}

// EventIndex addresses an event by its sequence number, even in a sparse history.
func EventIndex(events []Event, seq int) int {
	if seq <= 0 {
		return -1
	}
	if idx := seq - 1; idx < len(events) && events[idx].Seq == seq {
		return idx
	}
	for i := range events {
		if events[i].Seq == seq {
			return i
		}
	}
	return -1
}

// Superseded reports whether a later event made a queued report obsolete.
func Superseded(events []Event, idx int) bool {
	e := events[idx]
	for _, later := range events[idx+1:] {
		if e.SupersededBy(later) {
			return true
		}
	}
	return false
}
