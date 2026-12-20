package dbpools

import (
	"context"
	"errors"
	"fmt"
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
// and a successor must not get the lease by its expiry before that. The hold outlasts every supervisor's stop budget
// (the hub's 10 s child wait, Docker's 15 s grace, the 20 s of systemd's TimeoutStopSec and of the hub edge's release
// wait), so only a stop that hangs past it lets the lease lapse before its release.
const WriterLeaseStopHold = 30 * time.Second

// LeaseExtend extends a held writer lease by ttl: a *db.DB's RenewManagerWriterLease or ReclaimManagerWriterLease.
type LeaseExtend func(context.Context, *db.ManagerWriterLease, time.Duration) error

// RenewWriterLease keeps lease extended with renew every ttl/3 until the returned stop is called. The end of ctx (the
// manager's run) does not end it: renewal goes on for at most WriterLeaseStopHold more, while the manager stops. A
// lease that expired during a process pause is taken back with reclaim; a superseded or released one calls onLost so
// the stale manager stops.
func RenewWriterLease(ctx context.Context, renew, reclaim LeaseExtend, lease *db.ManagerWriterLease, ttl time.Duration, onLost func(), logf func(string, ...any)) func() {
	return renewWriterLease(ctx, renew, reclaim, lease, ttl, WriterLeaseStopHold, onLost, logf)
}

func renewWriterLease(ctx context.Context, renew, reclaim LeaseExtend, lease *db.ManagerWriterLease, ttl, hold time.Duration, onLost func(), logf func(string, ...any)) func() {
	interval := max(ttl/3, 50*time.Millisecond)
	timeout := min(interval, 5*time.Second)
	slow := WriterLeaseSlowThreshold(ttl)
	if logf == nil {
		logf = func(string, ...any) {}
	}
	renewCtx, cancel := context.WithCancel(context.WithoutCancel(db.Control(ctx)))
	stopHold := context.AfterFunc(ctx, func() { // the run ended: the hold starts, and stop ends it sooner
		held := time.AfterFunc(hold, func() {
			if renewCtx.Err() == nil {
				logf("writer lease (epoch %d): still stopping after %s; renewal ends and the lease lapses", lease.Epoch, hold)
				cancel()
			}
		})
		context.AfterFunc(renewCtx, func() { held.Stop() })
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-renewCtx.Done():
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
				continue
			}
			if renewCtx.Err() != nil {
				return
			}
			if errors.Is(err, db.ErrWriterLeaseLost) {
				logf("writer lease lost (epoch %d superseded or released, %s): stopping manager", lease.Epoch, WriterLeaseDiag(&timing, err, total))
				if onLost != nil {
					onLost()
				}
				return
			}
			logf("writer lease renew failed (epoch %d, %s): %v", lease.Epoch, WriterLeaseDiag(&timing, err, total), err)
		}
	}()
	return func() {
		stopHold()
		cancel()
		<-done
	}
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
