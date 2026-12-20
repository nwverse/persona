package dbpools

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// WriterLeaseSlowThreshold is half the renewal interval, bounded to keep lease delays visible.
func WriterLeaseSlowThreshold(ttl time.Duration) time.Duration {
	return min(max(ttl/6, 25*time.Millisecond), time.Second)
}

func writerLeasePoolName(role db.PoolRole) string {
	if role == db.PoolPrimary {
		return "primary"
	}
	return role.String()
}

// WriterLeaseDiag formats the failed phase or the slower measured phase of a lease operation.
func WriterLeaseDiag(timing *db.WriterLeaseTiming, err error, total time.Duration) string {
	var phase string
	var leaseErr *db.WriterLeaseError
	switch {
	case errors.As(err, &leaseErr):
		phase = leaseErr.Phase
		timing = &db.WriterLeaseTiming{PoolRole: leaseErr.PoolRole, AcquireDur: leaseErr.AcquireDur, ExecDur: leaseErr.ExecDur}
	case timing != nil && *timing != (db.WriterLeaseTiming{}):
		phase = db.WriterLeasePhasePoolAcquire
		if timing.ExecDur > timing.AcquireDur {
			phase = db.WriterLeasePhaseSQLExec
		}
	case errors.Is(err, db.ErrPoolSaturated):
		return fmt.Sprintf("phase=%s total=%s", db.WriterLeasePhasePoolAcquire, total.Round(time.Millisecond))
	default:
		return fmt.Sprintf("phase=unknown total=%s", total.Round(time.Millisecond))
	}
	return fmt.Sprintf("phase=%s pool=%s acquire=%s sql_exec=%s total=%s",
		phase, writerLeasePoolName(timing.PoolRole), timing.AcquireDur.Round(time.Millisecond),
		timing.ExecDur.Round(time.Millisecond), total.Round(time.Millisecond))
}

// AcquireWriterLease retries a lease acquisition until it succeeds or ctx is canceled.
func AcquireWriterLease(ctx context.Context, acquire func(context.Context, string, time.Duration) (*db.ManagerWriterLease, error), holder string, ttl, retry time.Duration, logf func(string, ...any)) (*db.ManagerWriterLease, error) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	slow := WriterLeaseSlowThreshold(ttl)
	loggedWait := false
	var ticker *time.Ticker
	defer func() {
		if ticker != nil {
			ticker.Stop()
		}
	}()
	for {
		var timing db.WriterLeaseTiming
		start := time.Now()
		lease, err := acquire(db.WithWriterLeaseTiming(ctx, &timing), holder, ttl)
		total := time.Since(start)
		switch {
		case err != nil:
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			logf("writer lease acquire failed (retrying, %s): %v", WriterLeaseDiag(&timing, err, total), err)
		case lease != nil:
			if total >= slow {
				logf("writer lease acquire slow (epoch %d, %s)", lease.Epoch, WriterLeaseDiag(&timing, nil, total))
			}
			return lease, nil
		default:
			if total >= slow {
				logf("writer lease acquire probe slow (%s)", WriterLeaseDiag(&timing, nil, total))
			}
			if !loggedWait {
				loggedWait = true
				logf("writer lease held by another active manager; waiting for release or expiry")
			}
		}
		if ticker == nil {
			ticker = time.NewTicker(retry)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

// WriterLeaseStopHold bounds how long a stopping manager keeps renewing its writer lease after its run ended. Its stop
// drains in-flight work, stops its machine connections and extensions and releases the lease last (assistant/main.go),
// and while it renews, no successor gets the lease by its expiry. Nothing bounds that stop as a whole: it waits for its
// background jobs without a deadline, and no supervisor ends it within the hold (a standalone manager's systemd unit
// leaves TimeoutStopSec at its 90 s default; the hub edge's slot switch does not kill an old hub's manager that outlives
// the hub). So the hold is not what keeps two managers from acting at once: when it runs out, or the lease is lost, the
// fence ends (WriterLeaseFence) and the stopping manager sends nothing more, a third of the TTL before a successor can
// acquire the lease.
const WriterLeaseStopHold = 30 * time.Second

// LeaseExtend extends a held writer lease by ttl: a *db.DB's RenewManagerWriterLease or ReclaimManagerWriterLease.
type LeaseExtend func(context.Context, *db.ManagerWriterLease, time.Duration) error

var (
	errWriterLeaseLapsed  = fmt.Errorf("%w: not renewed in time", db.ErrWriterLeaseLost)
	errWriterLeaseStopped = fmt.Errorf("%w: its renewal ended", db.ErrWriterLeaseLost)
)

// WriterLeaseFence says, as the context of a manager's outward sends (Context), whether the manager is still sure that it
// alone holds its writer lease. A renewal that succeeds makes it sure for two thirds of the TTL from when that renewal
// began; in the last third no other manager can acquire the lease yet, so a send under way sees its context end before
// another manager can send the same thing. A lapse (no renewal succeeded in time) ends the current context, and a later
// renewal that succeeds opens a new one; the end of the renewal (stop, the stop hold ran out, the lease was lost) ends it
// for good. A nil fence is a manager without a writer lease: its context never ends.
type WriterLeaseFence struct {
	mu     sync.Mutex
	ctx    context.Context
	cancel context.CancelCauseFunc
	until  time.Time   // the end of the stretch it is sure for
	lapse  *time.Timer // ends ctx at until
	ended  bool
}

func newWriterLeaseFence(from time.Time, sure time.Duration) *WriterLeaseFence {
	f := &WriterLeaseFence{until: from.Add(sure)}
	f.ctx, f.cancel = context.WithCancelCause(context.Background())
	f.lapse = time.AfterFunc(time.Until(f.until), f.lapsed)
	return f
}

// Context ends when the manager can no longer be sure that it alone holds its writer lease; its cause wraps
// db.ErrWriterLeaseLost. Take it again for each send: after a lapse, a renewal that succeeds opens a new one.
func (f *WriterLeaseFence) Context() context.Context {
	if f == nil {
		return context.Background()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ctx
}

func (f *WriterLeaseFence) lapsed() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if time.Now().Before(f.until) { // renewed meanwhile: the timer is armed again
		return
	}
	f.cancel(errWriterLeaseLapsed)
}

// extend makes the fence sure until from+sure, from being when the renewal that succeeded began.
func (f *WriterLeaseFence) extend(from time.Time, sure time.Duration) {
	until := from.Add(sure)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ended || !until.After(f.until) || !until.After(time.Now()) {
		return
	}
	f.until = until
	if f.ctx.Err() != nil {
		f.ctx, f.cancel = context.WithCancelCause(context.Background())
	}
	f.lapse.Reset(time.Until(until))
}

func (f *WriterLeaseFence) end(cause error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.ended {
		f.ended = true
		f.lapse.Stop()
		f.cancel(cause)
	}
}

// RenewWriterLease keeps lease extended with renew every ttl/3 until the returned stop is called, and returns the
// fence of the manager's outward sends. The end of ctx (the manager's run; one already ended starts it at once) does
// not end the renewal: it goes on for at most WriterLeaseStopHold more, while the manager stops. A lease that expired
// during a process pause is taken back with reclaim; a superseded or released one ends the fence and calls onLost so
// the stale manager stops. The fence ends before stop returns or onLost is called, and once stop returned, the renewal
// logs nothing more.
func RenewWriterLease(ctx context.Context, renew, reclaim LeaseExtend, lease *db.ManagerWriterLease, ttl time.Duration, onLost func(), logf func(string, ...any)) (stop func(), fence *WriterLeaseFence) {
	return renewWriterLease(ctx, renew, reclaim, lease, ttl, WriterLeaseStopHold, onLost, logf)
}

func renewWriterLease(ctx context.Context, renew, reclaim LeaseExtend, lease *db.ManagerWriterLease, ttl, hold time.Duration, onLost func(), logf func(string, ...any)) (func(), *WriterLeaseFence) {
	interval := max(ttl/3, 50*time.Millisecond)
	timeout := min(interval, 5*time.Second)
	slow := WriterLeaseSlowThreshold(ttl)
	sure := ttl - ttl/3
	if logf == nil {
		logf = func(string, ...any) {}
	}
	fence := newWriterLeaseFence(time.Now(), sure) // renewal starts right after the lease was acquired
	renewCtx, cancel := context.WithCancel(context.WithoutCancel(db.Control(ctx)))
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer cancel()
		cause := errWriterLeaseStopped
		defer func() { fence.end(cause) }()
		t := time.NewTicker(interval)
		defer t.Stop()
		var held *time.Timer
		defer func() {
			if held != nil {
				held.Stop()
			}
		}()
		running, holding := ctx.Done(), (<-chan time.Time)(nil)
		for {
			select {
			case <-renewCtx.Done():
				return
			case <-running: // the run ended: the hold starts, and stop ends it sooner
				running, held = nil, time.NewTimer(hold)
				holding = held.C
				continue
			case <-holding:
				logf("writer lease (epoch %d): still stopping after %s; renewal ends, sends stop and the lease lapses", lease.Epoch, hold)
				cause = fmt.Errorf("%w: still stopping after %s", db.ErrWriterLeaseLost, hold)
				return
			case <-t.C:
			}
			var timing db.WriterLeaseTiming
			timedCtx := db.WithWriterLeaseTiming(renewCtx, &timing)
			callCtx, callCancel := context.WithTimeout(timedCtx, timeout)
			start := time.Now()
			err := renew(callCtx, lease, ttl)
			total := time.Since(start)
			callCancel()
			if err == nil && total >= slow {
				logf("writer lease renew slow (epoch %d, %s)", lease.Epoch, WriterLeaseDiag(&timing, nil, total))
			}
			if errors.Is(err, db.ErrWriterLeaseLost) && renewCtx.Err() == nil {
				timing = db.WriterLeaseTiming{}
				start = time.Now()
				err = ReclaimWriterLease(timedCtx, reclaim, lease, ttl, timeout, logf)
				total = time.Since(start)
			}
			if err == nil {
				fence.extend(start, sure)
				continue
			}
			if renewCtx.Err() != nil {
				return
			}
			if errors.Is(err, db.ErrWriterLeaseLost) {
				logf("writer lease lost (epoch %d superseded or released, %s): stopping manager", lease.Epoch, WriterLeaseDiag(&timing, err, total))
				cause = err
				fence.end(cause)
				if onLost != nil {
					onLost()
				}
				return
			}
			logf("writer lease renew failed (epoch %d, %s): %v", lease.Epoch, WriterLeaseDiag(&timing, err, total), err)
		}
	}()
	return func() {
		cancel()
		<-done
	}, fence
}

// ReclaimWriterLease extends lease with reclaim within timeout, also after it expired, as long as no other manager
// acquired it meanwhile.
func ReclaimWriterLease(ctx context.Context, reclaim LeaseExtend, lease *db.ManagerWriterLease, ttl, timeout time.Duration, logf func(string, ...any)) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	err := reclaim(ctx, lease, ttl)
	if err == nil && logf != nil {
		logf("writer lease reclaimed (epoch %d)", lease.Epoch)
	}
	return err
}
