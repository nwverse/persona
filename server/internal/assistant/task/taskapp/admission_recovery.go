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
	"github.com/nwverse/persona/server/internal/assistant/todo/queuedplans"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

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

func (r *AdmissionRecovery) Recover(busy func(string) bool, scan func(VisitAdmission)) error {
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
		// Local ownership is per to-do, but multiple plans may still need a probe.
		if busy(todo) {
			pending[key] = true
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

// Retry gives unfinished startup work one bounded pass before the regular sweep.
func (r *AdmissionRecovery) Retry(ctx context.Context, timeout time.Duration, before time.Time, recoverClaims func(context.Context, time.Time) error, logf func(string, ...any)) {
	if r.Load() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := recoverClaims(ctx, before); err != nil {
		logf("admission queue: recover stale claims: %v", err)
	}
}

// StaleClosedAdmission checks durable state because a previous manager may have
// reopened or deleted the to-do without removing its closed launch receipt.
func StaleClosedAdmission(ctx context.Context, store interface {
	GetTodo(context.Context, string) (*db.TodoRow, error)
}, id string, marked bool) (bool, error) {
	if !marked {
		return false, nil
	}
	if store == nil {
		return false, startfailure.ErrStillPending
	}
	row, err := store.GetTodo(ctx, id)
	if errors.Is(err, db.ErrTodoNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if row == nil {
		return false, startfailure.ErrStillPending
	}
	return row.DoneAt == nil, nil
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
			r.Retry(ctx, timeout, before, recoverClaims, logf)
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

// QueuedAssignments keeps ambiguous execution bindings nil, including two matching tasks in one plan.
func QueuedAssignments[P, T any](plans []P, started func(P) ([]T, bool), binding func(*T) (string, bool)) map[string]*T {
	out := make(map[string]*T)
	for _, plan := range plans {
		tasks, ok := started(plan)
		if !ok {
			continue
		}
		for i := range tasks {
			id, queued := binding(&tasks[i])
			if !queued || id == "" {
				continue
			}
			if _, found := out[id]; found {
				out[id] = nil
			} else {
				out[id] = &tasks[i]
			}
		}
	}
	return out
}

// QueuedAssignmentsForIDs matches the single-ID store query, which counts distinct
// plans and keeps the first matching task within each plan.
func QueuedAssignmentsForIDs[T any](ctx context.Context, store any, ids []string, decode func(db.TaskPlanRow) []T) (map[string]*T, error) {
	st, ok := store.(interface {
		TaskPlansQueuedForTodos(context.Context, []string) ([]db.TaskPlanRow, error)
	})
	if !ok || len(ids) == 0 {
		return map[string]*T{}, nil
	}
	rows, err := st.TaskPlansQueuedForTodos(ctx, ids)
	if err != nil {
		return nil, err
	}
	return queuedplans.Unique(rows, ids, func(row db.TaskPlanRow) json.RawMessage { return row.Tasks }, decode), nil
}
