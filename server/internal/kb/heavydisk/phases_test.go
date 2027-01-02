package heavydisk

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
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

// The seed and step are part of each failure, so every interleaving is replayable.
// Two owners and an independent host descriptor share the same lock file.
type phaseModelContext struct {
	context.Context
	done  chan struct{}
	cause atomic.Int32
}

func newPhaseModelContext(parent context.Context) *phaseModelContext {
	return &phaseModelContext{Context: parent, done: make(chan struct{})}
}
func (c *phaseModelContext) Done() <-chan struct{} { return c.done }
func (c *phaseModelContext) Err() error {
	switch c.cause.Load() {
	case 1:
		return context.Canceled
	case 2:
		return context.DeadlineExceeded
	default:
		return nil
	}
}
func (c *phaseModelContext) Deadline() (time.Time, bool) {
	if c.cause.Load() == 2 {
		return time.Now().Add(-time.Second), true
	}
	return c.Context.Deadline()
}
func (c *phaseModelContext) stop(cause int32) {
	if c.cause.CompareAndSwap(0, cause) {
		close(c.done)
	}
}

type phaseModelOwner struct {
	parent     *phaseModelContext
	admission  *Session
	admitted   bool
	capability context.Context
	phase      context.Context
	end        func()
	writing    bool
}

func TestDiskPhaseBoundedSeededInterleavings(t *testing.T) {
	switch runtime.GOOS {
	case "linux", "darwin", "freebsd", "netbsd", "openbsd", "dragonfly":
	default:
		t.Skip("host-exclusion model requires flock")
	}
	coverage := [9]int{}
	// Prefix forces the critical model-wait/host-busy/cancel/timeout transitions;
	// seeded suffixes explore both owners sharing claims and repeated releases.
	prefix := []int{0, 1, 6, 2, 7, 2, 4, 3, 8, 0, 1, 5, 2, 3, 8}
	for seed := int64(0); seed < 32; seed++ {
		t.Run(fmt.Sprintf("seed_%d", seed), func(t *testing.T) {
			_, l := phaseFixture(t)
			owners := [2]phaseModelOwner{}
			for i := range owners {
				owners[i].parent = newPhaseModelContext(t.Context())
			}
			var host *Session
			hostHeld := false
			defer func() {
				host.End()
				for i := range owners {
					a := &owners[i]
					a.parent.stop(1)
					if a.end != nil {
						a.end()
					}
					a.admission.End()
				}
			}()
			rng := rand.New(rand.NewSource(seed))
			for step := 0; step < len(prefix)+128; step++ {
				op, owner := rng.Intn(9), rng.Intn(2)
				if step < len(prefix) {
					op, owner = prefix[step], 0
				}
				a := &owners[owner]
				fail := func(format string, args ...any) {
					t.Helper()
					t.Fatalf("seed=%d step=%d op=%d owner=%d: %s", seed, step, op, owner, fmt.Sprintf(format, args...))
				}
				wantFailure := func() error {
					if err := a.parent.Err(); err != nil {
						return err
					}
					if hostHeld {
						return ErrBusy
					}
					return nil
				}
				switch op {
				case 0: // admission
					if a.admitted {
						break
					}
					want := wantFailure()
					session, err := l.Begin(a.parent)
					if !errors.Is(err, want) {
						fail("admit=%v want=%v", err, want)
					}
					if want == nil {
						a.admission, a.admitted = session, true
					}
					coverage[op]++
				case 1: // release admission before model/network wait
					if a.admission == nil {
						break
					}
					a.capability = WithPhases(a.parent, a.admission)
					a.admitted = false
					coverage[op]++
				case 2: // commit phase
					if a.capability == nil || a.writing {
						break
					}
					want := wantFailure()
					phase, end, err := BeginPhase(a.capability)
					if want != nil {
						if !errors.Is(err, ErrPhase) || !errors.Is(err, want) {
							fail("phase=%v want=%v", err, want)
						}
					} else {
						if err != nil {
							fail("phase=%v", err)
						}
						if deadline, ok := phase.Deadline(); !ok || time.Until(deadline) > PhaseTimeout {
							fail("missing phase budget")
						}
						a.phase, a.end, a.writing = phase, end, true
					}
					coverage[op]++
				case 3: // explicit, idempotent release
					a.admission.End()
					a.admission.End()
					a.admitted = false
					if a.end != nil {
						a.end()
						a.end()
					}
					a.writing = false
					coverage[op]++
				case 4, 5: // cancellation/deadline do not release an active writer
					a.parent.stop(int32(op - 3))
					if a.writing {
						select {
						case <-a.phase.Done():
						case <-time.After(10 * time.Second):
							fail("phase did not receive cancellation")
						}
					}
					coverage[op]++
				case 6: // the host may win only when all local owners released
					if hostHeld {
						break
					}
					local := 0
					for i := range owners {
						if owners[i].admitted {
							local++
						}
						if owners[i].writing {
							local++
						}
					}
					session, err := New(l.Path()).Begin(t.Context())
					if local > 0 {
						if !errors.Is(err, ErrBusy) {
							session.End()
							fail("host entered active local claim: %v", err)
						}
					} else {
						if err != nil {
							fail("host could not enter model wait: %v", err)
						}
						host, hostHeld = session, true
					}
					coverage[op]++
				case 7:
					host.End()
					host.End()
					hostHeld = false
					coverage[op]++
				case 8: // fresh lifecycle only after the previous writer ended
					if a.admitted || a.writing {
						break
					}
					a.parent.stop(1)
					*a = phaseModelOwner{parent: newPhaseModelContext(t.Context())}
					coverage[op]++
				}
				count := 0
				for i := range owners {
					if owners[i].admitted {
						count++
					}
					if owners[i].writing {
						count++
					}
				}
				if got := holders(l); got != count || hostHeld && count != 0 {
					fail("holders=%d model=%d host=%v", got, count, hostHeld)
				}
				probe, err := New(l.Path()).TryAcquire(t.Context())
				if count > 0 || hostHeld {
					if !errors.Is(err, ErrBusy) {
						probe.Release()
						fail("independent probe ignored active claims: %v", err)
					}
				} else if err != nil {
					fail("idle disk unavailable: %v", err)
				}
				probe.Release()
			}
		})
	}
	for op, n := range coverage {
		if n == 0 {
			t.Fatalf("model action %d was never exercised", op)
		}
	}
}
