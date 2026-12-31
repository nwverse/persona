package taskapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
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
	q.NextAt = startfailure.ReleasedDeadline(q.NextAt, now, interval, reconnect, blocker)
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

// PlanTaskSettlementStore checks the same locked task for both outcomes.
type PlanTaskSettlementStore interface {
	FailTodoForPlanTask(context.Context, string, string, time.Time, string, int, string, ...*db.TodoRun) (*db.TodoRow, error)
	LinkTodoAgentForPlanTask(context.Context, string, string, string, string, string, string, string, string, string, bool, time.Time, string, int, string, ...*db.TodoRun) ([]string, error)
}

// AdmissionWrite preserves a failed conditional write for the next sweep.
func AdmissionWrite(saved bool) error {
	if !saved {
		return errors.New("admission write did not commit")
	}
	return nil
}

// SettlementReadError preserves best-effort checks for unclaimed starts.
func SettlementReadError(err, missing error, claimed, keyed bool) error {
	if errors.Is(err, missing) && (claimed || keyed) {
		return db.ErrStartAttemptSuperseded
	}
	if claimed {
		return err
	}
	return nil
}

// AdmissionRecovery remembers only unfinished claims across startup passes.
// A new manager takes a fresh snapshot on its first pass.
type AdmissionRecovery struct {
	done    atomic.Bool
	mu      sync.Mutex
	pending map[admissionClaim]bool
}

type admissionClaim struct {
	plan, todo string
	index      int
	snapshot   string
}

func (r *AdmissionRecovery) Load() bool { return r.done.Load() }

// ClaimSnapshot stays stable when closure moves a claim out of the dispatch queue.
func (queue *TaskQueue[W]) ClaimSnapshot(run *db.TodoRun, op string) string {
	raw, _ := json.Marshal([3]any{queue, run, op})
	return string(raw)
}

// Tracks lets the ordinary sweep handle a closure outside the startup snapshot,
// even while a different machine has not answered. Avoid waiting behind node I/O.
func (r *AdmissionRecovery) Tracks(plan string, index int, todo, snapshot string) bool {
	if !r.mu.TryLock() {
		return true
	}
	defer r.mu.Unlock()
	return r.pending[admissionClaim{plan, todo, index, snapshot}]
}

// VisitAdmission runs the recovery action only for a claim from the first pass.
type VisitAdmission func(plan string, index int, todo string, snapshot string, apply func() error)

func (r *AdmissionRecovery) Recover(scan func(VisitAdmission)) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.Load() {
		return nil
	}
	pending := make(map[admissionClaim]bool)
	var failures []error
	scan(func(plan string, index int, todo string, snapshot string, apply func() error) {
		key := admissionClaim{plan, todo, index, snapshot}
		if r.pending != nil && !r.pending[key] {
			return
		}
		if err := apply(); err != nil {
			pending[key] = true
			if !errors.Is(err, startfailure.ErrStillPending) {
				failures = append(failures, fmt.Errorf("could not recover admission claim for %s: %w", todo, err))
			}
		}
	})
	r.pending = pending
	r.done.Store(len(pending) == 0)
	return errors.Join(failures...)
}

// Loop retries a failed startup pass on the next tick. Unrelated work
// continues even if a single store write keeps failing.
func (r *AdmissionRecovery) Loop(ctx context.Context, interval, timeout time.Duration, before time.Time, recoverClaims func(context.Context, time.Time) error, sweep func(context.Context), logf func(string, ...any)) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !r.Load() {
				rctx, cancel := context.WithTimeout(ctx, timeout)
				if err := recoverClaims(rctx, before); err != nil {
					logf("admission queue: recover stale claims: %v", err)
				}
				cancel()
			}
			sweep(ctx)
		}
	}
}

// SettleAdmission keeps the node reply in the caller while the store is
// unavailable. Each attempt releases its locks before backing off. A stopped
// manager leaves the durable launch marker for the next startup pass.
func SettleAdmission(ctx, running context.Context, claimed bool, timeout time.Duration, missing error, logf func(string, ...any), settle func(context.Context) error) error {
	if !claimed {
		return settle(ctx)
	}
	for delay := 25 * time.Millisecond; ; delay = min(2*delay, 5*time.Second) {
		// Give an in-flight reply one bounded write even during shutdown.
		// Only scheduling another attempt requires a running manager.
		attempt, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		err := settle(attempt)
		cancel()
		_, rejected := errors.AsType[*i18n.Message](err)
		if err == nil || rejected || errors.Is(err, missing) || errors.Is(err, db.ErrStartAttemptSuperseded) ||
			errors.Is(err, db.ErrTodoCompleted) || errors.Is(err, db.ErrTodoRunChanged) || errors.Is(err, db.ErrTodoNotFound) ||
			errors.Is(err, db.ErrTodoPutOff) || errors.Is(err, db.ErrTodoStateConflict) {
			return err
		}
		select {
		case <-running.Done():
			return running.Err()
		case <-time.After(delay):
			logf("admission: retry settlement after %v: %v", delay, err)
		}
	}
}

// ClaimTarget bounds the search for a link to this launch. Legacy claims
// may still carry a future retry deadline instead of an acquisition time.
func ClaimTarget(sent bool, machine string, since, queued, now time.Time) (string, time.Time) {
	if !sent {
		return "", time.Time{}
	}
	if since.IsZero() || since.After(now) {
		since = queued
	}
	return machine, since
}
