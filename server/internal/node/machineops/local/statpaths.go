package local

import "time"

// DefaultStatTimeout bounds one fs.stat batch: a path on a mount that does not answer is left
// missing rather than holding up the rest.
const DefaultStatTimeout = 3 * time.Second

// MaxStatPaths bounds one fs.stat request.
const MaxStatPaths = 200

const statWorkers = 8

// StatPathsBounded runs statFn across paths with bounded concurrency (statWorkers) and a batch
// deadline. Any path that has not answered by timeout keeps its makeMissing(asked) entry, and the
// buffered answers channel guarantees late workers never leak blocked on send.
func StatPathsBounded[T any](paths []string, timeout time.Duration, makeMissing func(string) T, statFn func(string) T) []T {
	if len(paths) > MaxStatPaths {
		paths = paths[:MaxStatPaths]
	}
	out := make([]T, len(paths))
	for i, asked := range paths {
		out[i] = makeMissing(asked)
	}
	type answer struct {
		i int
		s T
	}
	answers := make(chan answer, len(paths))
	slots := make(chan struct{}, statWorkers)
	for i, asked := range paths {
		go func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			answers <- answer{i, statFn(asked)}
		}()
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for range paths {
		select {
		case a := <-answers:
			out[a.i] = a.s
		case <-deadline.C:
			return out
		}
	}
	return out
}
