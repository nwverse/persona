package supervisequeue

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// Taking one round after another tells every signal exactly once, in rounds of whole tasks that respect the bound.
func TestRoundsTellEverySignalOnce(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		base := time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC)
		n := rapid.IntRange(0, 90).Draw(t, "signals")
		list := make([]Signal, n)
		for i := range list {
			list[i] = Signal{
				Todo: fmt.Sprint("t", rapid.IntRange(0, 45).Draw(t, "task")),
				Kind: rapid.SampledFrom([]string{SigInterrupted, SigReview, SigNeedsYou}).Draw(t, "kind"),
				Key:  fmt.Sprint(i),
				At:   base.Add(time.Duration(rapid.IntRange(0, 600).Draw(t, "raised")) * time.Second),
			}
		}
		size := rapid.IntRange(0, 100).Draw(t, "size")
		told, finished := map[string]int{}, map[string]bool{}
		left := list
		for rounds := 0; len(left) > 0; rounds++ {
			if rounds > n {
				t.Fatalf("%d signals are left after %d rounds", len(left), rounds)
			}
			in, rest := SplitRound(left, needsYou, func(round []int) bool { return len(round) <= size })
			round := Pick(left, in)
			tasks := map[string]bool{}
			for _, g := range round {
				if finished[g.Todo] {
					t.Fatalf("task %s is told in two rounds", g.Todo)
				}
				told[g.Key]++
				tasks[g.Todo] = true
			}
			if len(tasks) > RoundTasks || len(round) > size && len(tasks) != 1 {
				t.Fatalf("a round of %d signals and %d tasks, with room for %d", len(round), len(tasks), size)
			}
			for task := range tasks {
				finished[task] = true
			}
			left = Pick(left, rest)
			if slices.ContainsFunc(left, needsYou) && !slices.ContainsFunc(round, needsYou) {
				t.Fatal("a decision waits behind a round without one")
			}
		}
		for _, g := range list {
			if told[g.Key] != 1 {
				t.Fatalf("signal %s is told %d times", g.Key, told[g.Key])
			}
		}
	})
}
