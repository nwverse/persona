package historyread

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync/atomic"
	"testing"
)

func TestDefaultWorkersClamped(t *testing.T) {
	got := DefaultWorkers()
	want := min(max(runtime.GOMAXPROCS(0), 1), defaultMaxWorkers)
	if got != want || got < 1 || got > defaultMaxWorkers {
		t.Fatalf("DefaultWorkers() = %d, want %d in [1, %d]", got, want, defaultMaxWorkers)
	}
}

func TestCollectBoundedEmptyAndSingle(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		called := 0
		got, err := CollectBounded(t.Context(), []int(nil), 4, func(v int) (int, bool) {
			called++
			return v, true
		})
		if err != nil || len(got) != 0 || called != 0 {
			t.Fatalf("empty: got=%v err=%v called=%d", got, err, called)
		}
	})

	t.Run("empty_canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		got, err := CollectBounded(ctx, []int(nil), 4, func(v int) (int, bool) {
			return v, true
		})
		if !errors.Is(err, context.Canceled) || len(got) != 0 {
			t.Fatalf("empty canceled: got=%v err=%v", got, err)
		}
	})

	t.Run("single_kept", func(t *testing.T) {
		got, err := CollectBounded(t.Context(), []int{42}, 8, func(v int) (int, bool) {
			return v * 2, true
		})
		if err != nil || len(got) != 1 || got[0] != 84 {
			t.Fatalf("single kept: got=%v err=%v", got, err)
		}
	})

	t.Run("single_dropped", func(t *testing.T) {
		got, err := CollectBounded(t.Context(), []int{42}, 8, func(v int) (int, bool) {
			return 0, false
		})
		if err != nil || len(got) != 0 {
			t.Fatalf("single dropped: got=%v err=%v", got, err)
		}
	})

	t.Run("single_pre_canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		called := 0
		got, err := CollectBounded(ctx, []int{42}, 8, func(v int) (int, bool) {
			called++
			return v, true
		})
		if !errors.Is(err, context.Canceled) || len(got) != 0 || called != 0 {
			t.Fatalf("single canceled: got=%v err=%v called=%d", got, err, called)
		}
	})
}

func TestCollectBoundedRespectsWorkerLimitAndPreservesOrder(t *testing.T) {
	const (
		total   = 64
		maxWork = 4
	)
	items := make([]int, total)
	for i := range items {
		items[i] = i
	}

	var (
		active    atomic.Int64
		maxActive atomic.Int64
		entered   = make(chan struct{}, maxWork)
		release   = make(chan struct{})
		gateOnce  atomic.Bool
	)
	go func() {
		// Wait until all maxWork workers are simultaneously inside fn, proving real concurrency
		// without relying on wall-clock sleeps, then release them.
		for range maxWork {
			<-entered
		}
		close(release)
	}()

	got, err := CollectBounded(t.Context(), items, maxWork, func(v int) (string, bool) {
		cur := active.Add(1)
		for {
			prev := maxActive.Load()
			if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer active.Add(-1)

		if v < maxWork {
			entered <- struct{}{}
			<-release
		} else if !gateOnce.Load() {
			<-release
			gateOnce.Store(true)
		}
		if v%2 != 0 {
			return "", false
		}
		return fmt.Sprintf("item-%03d", v), true
	})
	if err != nil {
		t.Fatalf("CollectBounded error: %v", err)
	}
	if peak := maxActive.Load(); peak > maxWork {
		t.Fatalf("peak concurrency = %d, exceeds maxWorkers=%d", peak, maxWork)
	} else if peak != maxWork {
		t.Fatalf("peak concurrency = %d, want %d", peak, maxWork)
	}
	if len(got) != total/2 {
		t.Fatalf("len(got) = %d, want %d", len(got), total/2)
	}
	for i, s := range got {
		want := fmt.Sprintf("item-%03d", i*2)
		if s != want {
			t.Fatalf("got[%d] = %q, want %q (input order must be preserved)", i, s, want)
		}
	}
}

func TestCollectBoundedStopsDispatchingOnCancel(t *testing.T) {
	for _, workers := range []int{1, 4} {
		t.Run(fmt.Sprintf("workers=%d", workers), func(t *testing.T) {
			const total = 200
			items := make([]int, total)
			for i := range items {
				items[i] = i
			}

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			var (
				started atomic.Int64
				entered = make(chan struct{}, workers)
				release = make(chan struct{})
			)
			if workers > 1 {
				go func() {
					for range workers {
						<-entered
					}
					cancel()
					close(release)
				}()
			}

			got, err := CollectBounded(ctx, items, workers, func(v int) (int, bool) {
				n := started.Add(1)
				if workers == 1 {
					if n == 2 {
						cancel()
					}
					return v, true
				}
				if n <= int64(workers) {
					entered <- struct{}{}
					<-release
				}
				return v, true
			})
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("err = %v, want context.Canceled", err)
			}
			// Once every worker has started its first item and ctx is canceled, no worker should
			// pick up the remaining items.
			maxExpected := int64(workers)
			if workers == 1 {
				maxExpected = 2
			}
			if s := started.Load(); s > maxExpected {
				t.Fatalf("started %d items after cancel, want <= %d (total=%d)", s, maxExpected, total)
			}
			if int64(len(got)) != started.Load() {
				t.Fatalf("len(got) = %d, started = %d", len(got), started.Load())
			}
		})
	}
}

func TestCollectBoundedSmallBatchCapsWorkersToItemCount(t *testing.T) {
	items := []int{10, 20, 30}
	var started atomic.Int64
	got, err := CollectBounded(t.Context(), items, 16, func(v int) (int, bool) {
		started.Add(1)
		return v / 10, true
	})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if started.Load() != int64(len(items)) || len(got) != 3 || got[0] != 1 || got[1] != 2 || got[2] != 3 {
		t.Fatalf("got=%v started=%d, want [1 2 3] started=3", got, started.Load())
	}
}

func TestCollectBoundedPropagatesWorkerPanicAndAbortsDispatch(t *testing.T) {
	const (
		total   = 2000
		workers = 4
	)
	items := make([]int, total)
	for i := range items {
		items[i] = i
	}

	var (
		started atomic.Int64
		entered = make(chan struct{}, workers)
		allIn   = make(chan struct{})
		release = make(chan struct{})
	)
	go func() {
		// Wait until every worker holds its first item so sibling dispatch after the panic is exercised.
		for range workers {
			<-entered
		}
		close(allIn)
	}()

	var caught any
	func() {
		defer func() {
			caught = recover()
		}()
		_, _ = CollectBounded(t.Context(), items, workers, func(v int) (int, bool) {
			started.Add(1)
			if v < workers {
				entered <- struct{}{}
				<-allIn
				if v == 0 {
					defer close(release)
					panic("worker-boom")
				}
				<-release
			} else {
				runtime.Gosched()
			}
			return v, true
		})
	}()

	if caught != "worker-boom" {
		t.Fatalf("recovered panic = %v, want %q", caught, "worker-boom")
	}
	if s := started.Load(); s >= int64(total) {
		t.Fatalf("started %d items after worker panic, expected early abort (< %d)", s, total)
	}
}

func TestCollectBoundedDefaultWorkersWhenNonPositive(t *testing.T) {
	items := make([]int, 32)
	for i := range items {
		items[i] = i
	}
	got, err := CollectBounded(t.Context(), items, 0, func(v int) (int, bool) {
		return v + 1, v%3 == 0
	})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	wantLen := (len(items) + 2) / 3
	if len(got) != wantLen {
		t.Fatalf("len(got) = %d, want %d", len(got), wantLen)
	}
	for i, v := range got {
		if v != i*3+1 {
			t.Fatalf("got[%d] = %d, want %d", i, v, i*3+1)
		}
	}
}

func BenchmarkCollectBounded(b *testing.B) {
	items := make([]int, 512)
	for i := range items {
		items[i] = i
	}
	work := func(v int) (int, bool) {
		acc := v
		for j := range 256 {
			acc = (acc*31 + j) ^ (acc >> 3)
		}
		return acc, acc&1 == 0
	}
	for _, w := range []int{1, 4, 8} {
		b.Run(fmt.Sprintf("workers=%d", w), func(b *testing.B) {
			ctx := context.Background()
			b.ResetTimer()
			for range b.N {
				out, err := CollectBounded(ctx, items, w, work)
				if err != nil || len(out) == 0 {
					b.Fatalf("unexpected result: len=%d err=%v", len(out), err)
				}
			}
		})
	}
}
