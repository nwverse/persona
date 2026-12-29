package taskapp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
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

// Guard binds the locked task comparison to the target and acquisition time
// of a sent launch. An unsent claim has no link to reconcile.
func (q *TaskQueue[G, W, P]) Guard(ctx context.Context, sent bool, fallback string, now time.Time, matches func(json.RawMessage) bool) context.Context {
	var machine string
	since := q.NextAt
	if sent {
		machine = cmp.Or(q.ReconnectMachine, fallback)
		// Legacy claims may still carry a future retry deadline.
		if since.IsZero() || since.After(now) {
			since = q.QueuedAt
		}
	}
	return db.WithPlanClaimCheck(ctx, machine, since, matches)
}

// PlanTaskSettlementStore checks the same locked task for both outcomes.
type PlanTaskSettlementStore interface {
	FailTodoForPlanTask(context.Context, string, string, time.Time, string, int, string, ...*db.TodoRun) (*db.TodoRow, error)
	LinkTodoAgentForPlanTask(context.Context, string, string, string, string, string, string, string, string, string, bool, time.Time, string, int, string, ...*db.TodoRun) ([]string, error)
}

// AdmissionRecovery remembers only failed claims across startup passes.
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

// VisitAdmission runs the recovery action only for a claim from the first pass.
type VisitAdmission func(plan string, index int, todo string, snapshot string, apply func() bool)

func (r *AdmissionRecovery) Recover(scan func(VisitAdmission)) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.Load() {
		return nil
	}
	pending := make(map[admissionClaim]bool)
	var failures []error
	scan(func(plan string, index int, todo string, snapshot string, apply func() bool) {
		key := admissionClaim{plan, todo, index, snapshot}
		if r.pending != nil && !r.pending[key] {
			return
		}
		if !apply() {
			pending[key] = true
			failures = append(failures, errors.New("could not recover admission claim for "+todo))
		}
	})
	r.pending = pending
	r.done.Store(len(failures) == 0)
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
