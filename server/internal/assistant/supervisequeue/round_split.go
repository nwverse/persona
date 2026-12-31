package supervisequeue

import (
	"slices"
	"sort"
	"time"
)

// RoundTasks is how many tasks one supervision round tells of at most (#52112). A larger backlog goes out in several
// rounds, and what is left over waits as one.
const RoundTasks = 20

// SplitRound is which signals of list one round tells, and which wait for the next. A task keeps all it has to say in one
// round, the tasks with a signal that waits on a decision go first and then the tasks raised first, and both parts stay in
// list's order. fits says that a round is not too large; the first task goes also when it does not fit, as nothing smaller
// tells of it.
func SplitRound(list []Signal, decision func(Signal) bool, fits func(round []int) bool) (round, rest []int) {
	type task struct {
		decision bool
		raised   time.Time
		signals  []int
	}
	var tasks []task
	index := map[string]int{}
	all := make([]int, len(list))
	for i, g := range list {
		all[i] = i
		key := g.Todo
		if key == "" {
			key = "|" + g.ID() // it is about no task
		}
		n, seen := index[key]
		if !seen {
			n = len(tasks)
			index[key] = n
			tasks = append(tasks, task{raised: g.At})
		}
		if g.At.Before(tasks[n].raised) {
			tasks[n].raised = g.At
		}
		tasks[n].decision = tasks[n].decision || decision(g)
		tasks[n].signals = append(tasks[n].signals, i)
	}
	if len(tasks) < 2 || len(tasks) <= RoundTasks && fits(all) {
		return all, nil
	}
	slices.SortStableFunc(tasks, func(a, b task) int {
		if a.decision != b.decision {
			if a.decision {
				return -1
			}
			return 1
		}
		return a.raised.Compare(b.raised)
	})
	first := func(n int) (in, out []int) {
		for i, t := range tasks {
			if i < n {
				in = append(in, t.signals...)
			} else {
				out = append(out, t.signals...)
			}
		}
		slices.Sort(in)
		slices.Sort(out)
		return in, out
	}
	n := min(len(tasks), RoundTasks)
	if in, _ := first(n); !fits(in) {
		n = max(1, sort.Search(n-1, func(k int) bool { in, _ := first(k + 1); return !fits(in) }))
	}
	return first(n)
}

// Pick is the members of list that at names.
func Pick[T any](list []T, at []int) []T {
	out := make([]T, 0, len(at))
	for _, i := range at {
		out = append(out, list[i])
	}
	return out
}
