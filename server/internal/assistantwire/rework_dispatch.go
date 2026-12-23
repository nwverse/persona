package assistantwire

import "time"

// ReworkDispatch tracks one review rework delivery attempt until its send receipt and the
// matching worker turn are both observed. Persisting it with the auto-review ledger lets a
// turn event that arrives before the send returns join the later delivery receipt instead of
// being dropped; the receipt and the turn together confirm the new work round.
type ReworkDispatch struct {
	PendingAt      time.Time `json:"pending_at,omitzero"`
	PendingSession string    `json:"pending_session,omitempty"`
	PendingMachine string    `json:"pending_machine,omitempty"`
	TurnSeenAt     time.Time `json:"turn_seen_at,omitzero"`
}

// IsZero reports whether no delivery attempt or early turn observation is held.
func (d ReworkDispatch) IsZero() bool {
	return d.PendingAt.IsZero() && d.TurnSeenAt.IsZero() && d.PendingSession == "" && d.PendingMachine == ""
}

// ReworkState is the rework delivery and confirmation state embedded in an auto-review ledger record.
type ReworkState struct {
	ReworkStartedAt     time.Time      `json:"rework_started_at,omitzero"`
	ReworkDispatchedAt  time.Time      `json:"rework_dispatched_at,omitzero"`
	ReworkTargetSession string         `json:"rework_target_session,omitempty"`
	ReworkTargetMachine string         `json:"rework_target_machine,omitempty"`
	ReworkDispatch      ReworkDispatch `json:"rework_dispatch,omitzero"`
}
