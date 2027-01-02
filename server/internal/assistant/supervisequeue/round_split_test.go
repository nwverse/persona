package supervisequeue

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

func needsYou(g Signal) bool { return g.Kind == SigNeedsYou }

func TestSplitRound(t *testing.T) {
	base := time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC)
	signal := func(todo string, minute int) Signal {
		return Signal{Todo: todo, Kind: SigInterrupted, Key: fmt.Sprint(todo, minute), At: base.Add(time.Duration(minute) * time.Minute)}
	}
	var many []Signal
	for i := range RoundTasks + 1 {
		many = append(many, signal(fmt.Sprintf("t%02d", i), i))
	}
	upTo := func(n int) func([]int) bool { return func(round []int) bool { return len(round) <= n } }
	seq := func(from, to int) (out []int) {
		for i := from; i < to; i++ {
			out = append(out, i)
		}
		return out
	}
	asks := signal("d", 7)
	asks.Kind = SigNeedsYou
	noTask := []Signal{{Kind: SigDirectionIdle, Key: "a", RaisedBy: "one", Session: "one"}, signal("a", 0)}
	for name, tc := range map[string]struct {
		list        []Signal
		fits        func([]int) bool
		round, rest []int
	}{
		"nothing":                          {fits: upTo(0)},
		"it all fits":                      {list: many[:3], fits: upTo(3), round: seq(0, 3)},
		"one more task than a round has":   {list: many, fits: upTo(1000), round: seq(0, RoundTasks), rest: []int{RoundTasks}},
		"too large":                        {list: many[:9], fits: upTo(4), round: seq(0, 4), rest: seq(4, 9)},
		"the first alone is too large":     {list: many[:3], fits: upTo(0), round: []int{0}, rest: []int{1, 2}},
		"one task is never split":          {list: []Signal{signal("a", 0), signal("a", 1), signal("a", 2)}, fits: upTo(1), round: seq(0, 3)},
		"a task goes by its oldest":        {list: []Signal{signal("b", 5), signal("a", 9), signal("c", 6), signal("a", 1)}, fits: upTo(2), round: []int{1, 3}, rest: []int{0, 2}},
		"a decision does not wait a round": {list: []Signal{signal("a", 0), signal("b", 1), asks}, fits: upTo(2), round: []int{0, 2}, rest: []int{1}},
		"what is about no task is its own": {list: noTask, fits: upTo(1), round: []int{0}, rest: []int{1}},
	} {
		t.Run(name, func(t *testing.T) {
			round, rest := SplitRound(tc.list, needsYou, tc.fits)
			if !slices.Equal(round, tc.round) || !slices.Equal(rest, tc.rest) {
				t.Fatalf("round %v and rest %v, want %v and %v", round, rest, tc.round, tc.rest)
			}
		})
	}
}
