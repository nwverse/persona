package taskapp

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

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
