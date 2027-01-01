package heavydisk

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func phaseFixture(t *testing.T) (context.Context, *Lock) {
	t.Helper()
	l := New(filepath.Join(t.TempDir(), FileName))
	s, err := l.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.End)
	ctx := WithPhases(t.Context(), s)
	if s.Held() || SessionFrom(ctx).Held() {
		t.Fatal("phase context retained admission's hold")
	}
	return ctx, l
}

func TestDiskPhaseCancellationAndDeadlineRelease(t *testing.T) {
	ctx, l := phaseFixture(t)
	for _, expired := range []bool{false, true} {
		parent, cancel := context.WithCancel(ctx)
		if expired {
			cancel()
			parent, cancel = context.WithDeadline(ctx, time.Now().Add(-time.Second))
		}
		err := Scan(parent, func(scan context.Context) error {
			if !SessionFrom(scan).Held() {
				t.Fatal("disk phase did not acquire its own claim")
			}
			if deadline, ok := scan.Deadline(); !ok || time.Until(deadline) > PhaseTimeout {
				t.Fatal("disk phase has no bounded deadline")
			}
			cancel()
			return nil // Scan must still detect canceled work.
		})
		cancel()
		want := context.Canceled
		if expired {
			want = context.DeadlineExceeded
		}
		if !errors.Is(err, want) || !errors.Is(err, ErrPhase) || holders(l) != 0 {
			t.Fatalf("phase = %v, holders=%d; want %v and no holders", err, holders(l), want)
		}
	}
}

func TestDiskPhaseReleasesOnErrorAndPanic(t *testing.T) {
	ctx, l := phaseFixture(t)
	want := errors.New("synthetic read failure")
	if err := Scan(ctx, func(context.Context) error { return want }); !errors.Is(err, want) {
		t.Fatal(err)
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("synthetic panic did not propagate")
			}
		}()
		_ = Scan(ctx, func(context.Context) error { panic("synthetic panic") })
	}()
	if holders(l) != 0 {
		t.Fatalf("error or panic leaked %d holders", holders(l))
	}
}

func TestConcurrentDiskPhasesHaveIndependentClaims(t *testing.T) {
	ctx, l := phaseFixture(t)
	var workers sync.WaitGroup
	for range 16 {
		workers.Go(func() {
			for range 10 {
				if err := Scan(ctx, func(scan context.Context) error {
					if !SessionFrom(scan).Held() {
						t.Error("concurrent phase lost its claim")
					}
					return nil
				}); err != nil {
					t.Error(err)
				}
			}
		})
	}
	workers.Wait()
	if holders(l) != 0 {
		t.Fatalf("concurrent phases leaked %d holders", holders(l))
	}
}

type observedCancelContext struct {
	context.Context
	checked chan struct{}
	once    sync.Once
}

func (c *observedCancelContext) Err() error {
	err := c.Context.Err()
	c.once.Do(func() { close(c.checked) })
	return err
}

func TestAcquireRechecksCancellationAfterLocalContention(t *testing.T) {
	ctx, l := phaseFixture(t)
	parent, cancel := context.WithCancel(ctx)
	defer cancel()
	observed := &observedCancelContext{Context: parent, checked: make(chan struct{})}
	l.mu.Lock()
	result := make(chan error, 1)
	go func() {
		h, err := l.TryAcquire(observed)
		h.Release()
		result <- err
	}()
	<-observed.checked
	cancel()
	l.mu.Unlock()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) || holders(l) != 0 {
			t.Fatalf("canceled acquisition = %v, holders=%d", err, holders(l))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("canceled acquisition did not finish")
	}
}

func TestCanceledResumePreservesExistingClaimAndCannotReacquire(t *testing.T) {
	ctx, l := phaseFixture(t)
	s, err := l.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer s.End()
	parent, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.Resume(parent); err != nil {
		t.Fatalf("Resume of an existing claim = %v", err)
	}
	// Cancellation must not unlock underneath an admitted writer.
	if !s.Held() {
		t.Fatal("Resume released an existing claim before its writer ended")
	}
	s.End()
	if holders(l) != 0 {
		t.Fatal("ending the canceled writer leaked a claim")
	}
	if err := s.Resume(parent); !errors.Is(err, context.Canceled) || s.Held() {
		t.Fatalf("canceled reacquisition = %v, held=%v", err, s.Held())
	}
}

type expiredClockContext struct{ context.Context }

func (expiredClockContext) Deadline() (time.Time, bool) { return time.Now().Add(-time.Second), true }

func TestDiskDeadlineClassificationWithAndWithoutLock(t *testing.T) {
	locked, l := phaseFixture(t)
	for _, parent := range []context.Context{t.Context(), locked} {
		ctx := expiredClockContext{parent}
		if _, _, err := BeginPhase(ctx); !errors.Is(err, ErrPhase) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expired clock with healthy Err was admitted: %v", err)
		}
	}
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		err := Scan(locked, func(context.Context) error { return cause })
		if !errors.Is(err, ErrPhase) || !errors.Is(err, cause) || holders(l) != 0 {
			t.Fatalf("scan callback cancellation = %v, holders=%d", err, holders(l))
		}
	}
}

func TestEndPhaseCancelsTimerWithoutCancelingCaller(t *testing.T) {
	ctx, l := phaseFixture(t)
	phase, end, err := BeginPhase(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer end()
	end()
	if !errors.Is(phase.Err(), context.Canceled) || ctx.Err() != nil || holders(l) != 0 {
		t.Fatalf("phase release: phase=%v parent=%v holders=%d", phase.Err(), ctx.Err(), holders(l))
	}
}

func TestBeginPhasePreservesExplicitCancellationBeforeExpiredClock(t *testing.T) {
	locked, l := phaseFixture(t)
	for _, parent := range []context.Context{t.Context(), locked} {
		ctx, cancel := context.WithCancel(parent)
		cancel()
		_, _, err := BeginPhase(expiredClockContext{ctx})
		if !errors.Is(err, ErrPhase) || !errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || holders(l) != 0 {
			t.Fatalf("explicit cancellation lost to expired clock: %v, holders=%d", err, holders(l))
		}
	}
}
