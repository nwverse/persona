package transcriptindex

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/transcript/diskindex"
)

func diskindexMetaForTest(tb testing.TB, ino uint64, size int64, at time.Time) diskindex.Meta {
	tb.Helper()
	return diskindex.NewMeta(ino, size, at, at.Add(time.Second), 42, []byte{1})
}

func TestFlightGroupInvalidateCancelPreventsStalePublish(t *testing.T) {
	var fg FlightGroup[string, string]
	// Positive control: normal non-invalidated flight returns its value.
	if v, err := fg.Do(t.Context(), "ok", 5*time.Second, nil, func(_ context.Context) (string, error) {
		return "fresh-data", nil
	}); err != nil || v != "fresh-data" {
		t.Fatalf("normal flight = (%q, %v), want (\"fresh-data\", nil)", v, err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	type result struct {
		val string
		err error
	}
	resCh := make(chan result, 1)
	go func() {
		v, err := fg.Do(t.Context(), "k1", 5*time.Second, nil, func(_ context.Context) (string, error) {
			close(started)
			<-release
			// Even if the worker finishes with a nil error after cancellation, invalidated flights must never publish stale data.
			return "stale-data", nil
		})
		resCh <- result{v, err}
	}()
	<-started
	fg.InvalidateCancel(func(k string) bool { return k == "k1" })
	close(release)
	got := <-resCh
	if !errors.Is(got.err, context.Canceled) || got.val != "" {
		t.Fatalf("invalidated flight returned (%q, %v), want (\"\", context.Canceled)", got.val, got.err)
	}
}

func TestFlightGroupInvalidateThenInvalidateCancelCancelsDetachedWorker(t *testing.T) {
	var fg FlightGroup[string, string]
	started := make(chan struct{})
	workerCanceled := make(chan struct{})
	release := make(chan struct{})
	type result struct {
		val string
		err error
	}
	resCh := make(chan result, 1)
	go func() {
		v, err := fg.Do(t.Context(), "connA:sess1", 5*time.Second, nil, func(fctx context.Context) (string, error) {
			close(started)
			<-fctx.Done()
			close(workerCanceled)
			<-release
			return "", errors.New("stale pre-rotation error")
		})
		resCh <- result{v, err}
	}()
	<-started
	// Soft session invalidation detaches the key from future coalescing without cancelling the worker.
	fg.Invalidate(func(k string) bool { return k == "connA:sess1" })
	// Subsequent hard connection invalidation MUST still reach and cancel the detached worker.
	fg.InvalidateCancel(func(k string) bool { return k == "connA:sess1" })
	select {
	case <-workerCanceled:
	case <-time.After(3 * time.Second):
		t.Fatal("InvalidateCancel did not cancel worker previously detached by soft Invalidate")
	}
	close(release)
	got := <-resCh
	if !errors.Is(got.err, context.Canceled) || got.val != "" {
		t.Fatalf("detached invalidated flight returned (%q, %v), want (\"\", context.Canceled)", got.val, got.err)
	}
}

func TestFlightGroupNilAndPanicRecovery(t *testing.T) {
	var fg FlightGroup[string, string]
	// Nil match functions must be safe no-ops.
	fg.Invalidate(nil)
	fg.InvalidateCancel(nil)

	// Nil fn must return an error instead of panicking inside a goroutine.
	if v, err := fg.Do(t.Context(), "k-nil", time.Second, nil, nil); err == nil || v != "" {
		t.Fatalf("Do(nil fn) = (%q, %v), want error", v, err)
	}

	// Nil FlightGroup falls back to direct execution instead of panicking.
	var nilFG *FlightGroup[string, string]
	if v, err := nilFG.Do(t.Context(), "k", time.Second, nil, func(_ context.Context) (string, error) {
		return "direct", nil
	}); err != nil || v != "direct" {
		t.Fatalf("nil FlightGroup.Do = (%q, %v), want (\"direct\", nil)", v, err)
	}

	// A panicking worker must deliver an error (not (zero, nil)) and clean up the flight.
	v, err := fg.Do(t.Context(), "k-panic", time.Second, nil, func(_ context.Context) (string, error) {
		panic("worker crash")
	})
	if err == nil || !strings.Contains(err.Error(), "worker crash") || v != "" {
		t.Fatalf("panicking Do = (%q, %v), want panic error", v, err)
	}
	if w := fg.Waiters("k-panic"); w != 0 {
		t.Fatalf("Waiters after panic = %d, want 0", w)
	}
	// Subsequent flight on the same key works normally.
	if v, err := fg.Do(t.Context(), "k-panic", time.Second, nil, func(_ context.Context) (string, error) {
		return "recovered", nil
	}); err != nil || v != "recovered" {
		t.Fatalf("Do after panic = (%q, %v), want (\"recovered\", nil)", v, err)
	}
}

func TestFlightGroupTimeoutPreservesDeadlineExceeded(t *testing.T) {
	var fg FlightGroup[string, string]

	// When the bounded flight timeout elapses and fn returns (val, nil) afterward,
	// Do must report context.DeadlineExceeded instead of rewriting it to context.Canceled.
	v, err := fg.Do(t.Context(), "k-timeout-nil", time.Millisecond, nil, func(fctx context.Context) (string, error) {
		<-fctx.Done()
		return "late-result", nil
	})
	if !errors.Is(err, context.DeadlineExceeded) || v != "" {
		t.Fatalf("timed-out flight with nil err = (%q, %v), want (\"\", context.DeadlineExceeded)", v, err)
	}

	// Explicit invalidation still reports context.Canceled even if the flight also timed out.
	timedOut := make(chan struct{})
	release := make(chan struct{})
	type result struct {
		val string
		err error
	}
	resCh := make(chan result, 1)
	go func() {
		val, err := fg.Do(t.Context(), "k-timeout-invalidated", time.Millisecond, nil, func(fctx context.Context) (string, error) {
			<-fctx.Done()
			close(timedOut)
			<-release
			return "stale", nil
		})
		resCh <- result{val, err}
	}()
	<-timedOut
	fg.InvalidateCancel(func(k string) bool { return k == "k-timeout-invalidated" })
	close(release)
	got := <-resCh
	if !errors.Is(got.err, context.Canceled) || got.val != "" {
		t.Fatalf("invalidated timed-out flight = (%q, %v), want (\"\", context.Canceled)", got.val, got.err)
	}

	// A non-nil worker error on a non-invalidated timed-out flight is preserved.
	sentinel := errors.New("backend failure")
	v, err = fg.Do(t.Context(), "k-timeout-err", time.Millisecond, nil, func(fctx context.Context) (string, error) {
		<-fctx.Done()
		return "", sentinel
	})
	if !errors.Is(err, sentinel) || v != "" {
		t.Fatalf("timed-out flight with explicit err = (%q, %v), want (\"\", sentinel)", v, err)
	}
}

// An uninitialized Store finds nothing and keeps nothing.
func TestUninitializedStore(t *testing.T) {
	for _, st := range []*Store{nil, {}} {
		if st.Dir() != "" {
			t.Fatalf("uninitialized Store.Dir = %q, want empty", st.Dir())
		}
		if err := st.Save("k", diskindex.Meta{}, []byte("x")); err == nil {
			t.Fatal("uninitialized Store.Save returned nil error")
		}
		if _, _, ok := st.Load("k"); ok {
			t.Fatal("uninitialized Store.Load returned hit")
		}
		st.Delete("k")
	}
}

func TestDefaultCleansPath(t *testing.T) {
	// Default(dir) must share the same *Store for equivalent uncleaned paths.
	dir := filepath.Join(t.TempDir(), "cache")
	s1, err := Default(dir)
	if err != nil {
		t.Fatalf("Default(dir): %v", err)
	}
	s2, err := Default(dir + string(filepath.Separator) + ".")
	if err != nil {
		t.Fatalf("Default(dir/.): %v", err)
	}
	if s1 != s2 {
		t.Fatal("Default returned distinct *Store instances for equivalent uncleaned paths")
	}
}
