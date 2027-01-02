package historyread

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"
)

// defaultMaxWorkers caps local high-fanout disk scans so multi-core hosts (e.g. 64-core devboxes)
// get strong cold-scan speedups without saturating storage I/O pressure.
const defaultMaxWorkers = 8

// DefaultWorkers returns the bounded worker count for local history metadata scans:
// clamp(GOMAXPROCS, 1, 8).
func DefaultWorkers() int {
	return min(max(runtime.GOMAXPROCS(0), 1), defaultMaxWorkers)
}

// CollectBounded maps each element of items using fn with at most maxWorkers concurrent goroutines,
// collecting all results where fn reports keep == true.
//
// When maxWorkers <= 0, DefaultWorkers() is used. When len(items) <= 1 or the effective worker count
// is 1, fn runs synchronously on the caller's goroutine with zero extra goroutines.
//
// Cancellation: if ctx is already canceled or cancels mid-scan, no further items are dispatched and
// the function waits for in-flight workers to finish before returning (collected, ctx.Err()).
// Results collected before cancellation are returned in deterministic input order so callers that
// inspect partial output see stable ordering. Any panic in a worker stops sibling dispatch and is
// re-panicked on the caller's goroutine after all active workers finish, keeping the caller's own
// request recovery boundary (such as rpc.CatchHandlerPanic) intact.
func CollectBounded[T, R any](ctx context.Context, items []T, maxWorkers int, fn func(T) (R, bool)) ([]R, error) {
	if len(items) == 0 {
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if maxWorkers <= 0 {
		maxWorkers = DefaultWorkers()
	}
	workers := min(maxWorkers, len(items))
	if workers <= 1 {
		var out []R
		for _, item := range items {
			if err := ctx.Err(); err != nil {
				return out, err
			}
			if r, ok := fn(item); ok {
				out = append(out, r)
			}
		}
		return out, ctx.Err()
	}

	type slot struct {
		val  R
		keep bool
	}
	slots := make([]slot, len(items))
	var (
		next     atomic.Int64
		aborted  atomic.Bool
		panicMu  sync.Mutex
		panicVal any
		panicked bool
		wg       sync.WaitGroup
	)
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					aborted.Store(true)
					panicMu.Lock()
					if !panicked {
						panicked = true
						panicVal = r
					}
					panicMu.Unlock()
				}
			}()
			for {
				if ctx.Err() != nil || aborted.Load() {
					return
				}
				i := int(next.Add(1) - 1)
				if i >= len(items) {
					return
				}
				if r, ok := fn(items[i]); ok {
					slots[i] = slot{val: r, keep: true}
				}
			}
		}()
	}
	wg.Wait()
	if panicked {
		panic(panicVal)
	}
	var out []R
	for i := range slots {
		if slots[i].keep {
			out = append(out, slots[i].val)
		}
	}
	return out, ctx.Err()
}
