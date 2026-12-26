package spendcap_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/spendcap"
)

type leasedWindows struct {
	memWindowStore
	epoch    int64
	expires  time.Time
	renewed  chan struct{}
	checks   chan time.Time
	attempts int
}

func (w *leasedWindows) SpendCapWriter() (int64, time.Time, <-chan struct{}) {
	w.checks <- time.Now()
	return w.epoch, w.expires, w.renewed
}

func (w *leasedWindows) UpsertSpendCapWindowAtEpoch(ctx context.Context, u assistantwire.SpendingCapWindowUsage, epoch int64) error {
	w.attempts++
	if w.epoch != epoch || !w.expires.After(time.Now()) {
		return fmt.Errorf("write: %w", db.ErrWriterLeaseLost)
	}
	return w.memWindowStore.UpsertSpendCapWindow(ctx, u)
}

func (w *leasedWindows) renew(epoch int64) {
	w.epoch, w.expires = epoch, time.Now().Add(time.Minute)
	old := w.renewed
	w.renewed = make(chan struct{})
	close(old)
}

func lostWriter(t *testing.T) (*leasedWindows, *spendcap.Limiter, func()) {
	w := &leasedWindows{epoch: 1, expires: time.Now(), renewed: make(chan struct{}), checks: make(chan time.Time, 64)}
	l := spendcap.New(spendcap.WithWindowStore(w), spendcap.WithWriterLeaseLoss(db.ErrWriterLeaseLost))
	record := func() { l.RecordModelCall(t.Context(), "model", "test", aiwire.Usage{InputTokens: 1}, false) }
	record()
	return w, l, record
}

func TestSpendCapLeaseRetryCoalescesAndWakesOnRenewal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, l, record := lostWriter(t)
		last := <-w.checks
		for _, delay := range []time.Duration{2, 4, 8, 8} {
			for range 10 {
				record()
			}
			select {
			case checked := <-w.checks:
				if checked.Sub(last) != delay*time.Second {
					t.Fatalf("lease check after %v, want %v", checked.Sub(last), delay*time.Second)
				}
				last = checked
			case <-time.After(9 * time.Second):
				t.Fatal("no lease check by the retry ceiling")
			}
			synctest.Wait()
			if w.attempts != 1 {
				t.Fatalf("unrenewed writer tried %d writes", w.attempts)
			}
		}
		l.Reset(assistantwire.SpendingCapWindowDaily)
		record()
		w.renew(1)
		synctest.Wait()
		if w.attempts != 3 || len(w.rows) != 2 {
			t.Fatalf("renewal did not flush both windows immediately: %d attempts, %v", w.attempts, w.rows)
		}
		for _, row := range w.rows {
			want := 42
			if row.Window == assistantwire.SpendingCapWindowDaily {
				want = 1
			}
			if int(row.Calls) != want {
				t.Fatalf("%s calls = %d, want %d", row.Window, row.Calls, want)
			}
		}
		<-w.checks // the renewal check
		select {
		case <-w.checks:
			t.Fatal("stale retry fired after recovery")
		case <-time.After(10 * time.Second):
		}
	})
}

func TestSpendCapLeaseRetryRejectsSuccessor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, l, record := lostWriter(t)
		w.renew(2)
		synctest.Wait()
		record()
		if err := l.Flush(t.Context()); !errors.Is(err, db.ErrWriterLeaseLost) {
			t.Fatalf("explicit flush crossed epochs: %v", err)
		}
		if err := l.Shutdown(t.Context()); !errors.Is(err, db.ErrWriterLeaseLost) {
			t.Fatalf("shutdown crossed epochs: %v", err)
		}
		if w.attempts != 1 || l.Snapshot().Daily.Calls != 2 {
			t.Fatalf("successor received stale totals or pending usage was lost: %d attempts", w.attempts)
		}
	})
}

func TestSpendCapLeaseRetryExplicitFlushAndShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, l, record := lostWriter(t)
		if err := l.Flush(t.Context()); !errors.Is(err, db.ErrWriterLeaseLost) {
			t.Fatalf("flush did not report the lost lease: %v", err)
		}
		record()
		if w.attempts != 2 {
			t.Fatalf("automatic write bypassed the explicit failure: %d", w.attempts)
		}
		w.expires = time.Now().Add(time.Minute)
		if err := l.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
		w.renew(1)
		synctest.Wait()
		if w.attempts != 4 || len(w.rows) != 2 {
			t.Fatalf("shutdown did not drain exactly once: %d writes", w.attempts)
		}
	})
}

func TestSpendCapLeaseRetryCannotMoveToAnotherStore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		old, l, record := lostWriter(t)
		next := &leasedWindows{epoch: 2, expires: time.Now().Add(time.Minute), checks: make(chan time.Time, 8)}
		l.Configure(spendcap.WithWindowStore(nil))
		l.Configure(spendcap.WithWindowStore(next))
		old.renew(1)
		synctest.Wait()
		record()
		if err := l.Flush(t.Context()); !errors.Is(err, db.ErrWriterLeaseLost) {
			t.Fatalf("replacement store accepted a stale flush: %v", err)
		}
		if next.attempts != 0 || next.upserts.Load() != 0 || old.attempts != 1 || l.Snapshot().Daily.Calls != 2 {
			t.Fatal("replacement replayed or dropped dirty usage")
		}
	})
}
