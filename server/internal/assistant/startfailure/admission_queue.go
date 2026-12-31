package startfailure

import (
	"bytes"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// TaskQueue persists an admission wait across hub restarts.
type TaskQueue[W any] struct {
	Reason           string         `json:"reason"`          // Localized refusal shown on the task card.
	Key              string         `json:"key,omitempty"`   // Stable refusal key, when known.
	Attempt          int            `json:"attempt"`         // Refusals in this queue episode.
	QueuedAt         time.Time      `json:"queued_at"`       // First refusal in this episode.
	NextAt           time.Time      `json:"next_at"`         // Retry deadline or ordinary claim acquisition time.
	Retry            bool           `json:"retry,omitempty"` // A retry has already reported its first failure.
	Claimed          bool           `json:"claimed,omitempty"`
	Blockers         []string       `json:"blockers,omitempty"`
	Gateway          *GatewayWait   `json:"gateway_wait,omitempty"`
	Workspace        *W             `json:"workspace_wait,omitempty"`
	Placement        *PlacementWait `json:"placement_wait,omitempty"`
	ReconnectMachine string         `json:"reconnect_machine,omitempty"`
}

// Released clears only the preflight ownership, preserving the wait episode.
func (q TaskQueue[W]) Released(now time.Time, interval time.Duration, reconnect, blocker bool) *TaskQueue[W] {
	q.Claimed = false
	q.NextAt = ReleasedDeadline(q.NextAt, now, interval, reconnect, blocker)
	return &q
}

// PlacementWait persists automatic placement state inside TaskQueue so hub restarts resume cleanly.
type PlacementWait struct {
	Version    int       `json:"version"`
	BatchID    string    `json:"batch_id,omitempty"`
	BatchSize  int       `json:"batch_size,omitempty"`
	BatchIndex int       `json:"batch_index,omitempty"`
	EnqueuedAt time.Time `json:"enqueued_at"`
	FallbackAt time.Time `json:"fallback_at"`
	DeferUntil time.Time `json:"defer_until,omitempty"`
	LastReason string    `json:"last_reason,omitempty"`
	Notified   bool      `json:"notified,omitempty"`
	// CapacityOnly marks the last selection as hard-eligible candidates blocked only by capacity; such a wait has
	// no 30-minute deadline.
	CapacityOnly bool `json:"capacity_only,omitempty"`
}

type GatewayWait struct {
	Pool     assistantwire.GatewayQuotaPool `json:"pool"`
	Launcher string                         `json:"launcher"`
	Since    time.Time                      `json:"since"`
	Deadline time.Time                      `json:"deadline"`
}

// ClaimSnapshot stays stable when closure moves a claim out of the dispatch queue.
func (queue *TaskQueue[W]) ClaimSnapshot(run *assistantwire.TodoRun, op string) string {
	raw, _ := json.Marshal([3]any{queue, run, op})
	return string(raw)
}

// ReleasedDeadline pulls forward legacy max-wait claims and prerequisite
// waits. A reconnect deadline limits the lifetime of a node receipt.
func ReleasedDeadline(next, now time.Time, interval time.Duration, reconnect, blocker bool) time.Time {
	if !reconnect && next.After(now) && (blocker || next.After(now.Add(interval))) {
		return now
	}
	return next
}

// QueueFailure distinguishes an unanswered launch from a capacity timeout.
func QueueFailure(lang i18n.Lang, limit time.Duration, reason string, interrupted, reconnect bool) string {
	switch {
	case interrupted:
		return i18n.T(lang, "assistant-tasks.start_interrupted")
	case reconnect:
		return i18n.T(lang, "assistant-tasks.start_reconnect_expired")
	default:
		return i18n.T(lang, "assistant-tasks.admission_queue_timeout", i18n.Args{"limit": WaitWords(lang, limit), "reason": reason})
	}
}

// SameQueue compares the persisted representation, including the acquisition
// time, so a completion cannot settle another retry in the same episode.
func SameQueue[T any](current, expected *T) bool {
	if current == nil || expected == nil {
		return false
	}
	a, err := json.Marshal(current)
	b, otherErr := json.Marshal(expected)
	return err == nil && otherErr == nil && bytes.Equal(a, b)
}

// RuntimeBusyReason words the wait on the task's card in the owner's language.
func RuntimeBusyReason(l i18n.Lang, machine, code, key string, limit time.Duration) string {
	why := "assistant-tasks.runtime_busy_other"
	switch code {
	case proto.CodeAgyPoolFull:
		why = "assistant-tasks.runtime_busy_pool_full"
	case proto.CodeAgyUpgrading:
		why = "assistant-tasks.runtime_busy_upgrading"
	}
	if machine == "" {
		machine = i18n.T(l, "assistant-tasks.runtime_busy_this_computer")
	}
	return i18n.T(l, key, i18n.Args{
		"why":   i18n.T(l, why, i18n.Args{"machine": machine}),
		"limit": WaitWords(l, limit), // "1 hour", never "1h0m0s" (#24265)
	})
}
