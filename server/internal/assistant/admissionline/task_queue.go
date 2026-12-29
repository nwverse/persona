package admissionline

import (
	"cmp"
	"time"
)

// TaskQueue records a plan task waiting for an admission-gate retry. It is serialized inside the plan's task blob, so
// a hub restart resumes the wait: the loop reads NextAt back and retries when it is due.
type TaskQueue[Gateway, Workspace, Placement any] struct {
	// Reason is the last gate refusal rendered in the owner's language, shown on the task's card while it waits.
	Reason string `json:"reason"`
	// Key is the refusal's stable i18n key (admission_load, admission_stale…), empty when it cannot be resolved.
	Key string `json:"key,omitempty"`
	// Attempt is how many refusals this queueing stretch has seen.
	Attempt int `json:"attempt"`
	// QueuedAt is when the first refusal of this stretch happened.
	QueuedAt time.Time `json:"queued_at"`
	// NextAt is the retry deadline, or the acquisition time while an ordinary retry holds the claim.
	NextAt time.Time `json:"next_at"`
	// Retry: the start this record holds was itself a retry (the owner's Retry of a failed start, or task_retry), so
	// its first failure was told already. The queue loop starts it again as the same kind of start; a first start
	// that waited here and then fails is told as a first start's failure would be.
	Retry            bool       `json:"retry,omitempty"`
	Claimed          bool       `json:"claimed,omitempty"`
	Blockers         []string   `json:"blockers,omitempty"`
	Gateway          *Gateway   `json:"gateway_wait,omitempty"`
	Workspace        *Workspace `json:"workspace_wait,omitempty"`
	Placement        *Placement `json:"placement_wait,omitempty"`
	ReconnectMachine string     `json:"reconnect_machine,omitempty"`
}

// ClaimTarget identifies the computer and earliest link time of a sent
// launch. An unsent claim has no membership to reconcile.
func (q *TaskQueue[G, W, P]) ClaimTarget(sent bool, fallback string, now time.Time) (string, time.Time) {
	if !sent {
		return "", time.Time{}
	}
	since := q.NextAt
	// Legacy claims may still carry a future retry deadline.
	if since.IsZero() || since.After(now) {
		since = q.QueuedAt
	}
	return cmp.Or(q.ReconnectMachine, fallback), since
}
