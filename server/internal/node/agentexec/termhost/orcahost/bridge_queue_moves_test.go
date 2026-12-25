package orcahost

import (
	"math/rand/v2"
	"slices"
	"testing"
)

// The moves make the order asked for, one a message at most, and only one where one message was dragged.
func TestOrcaQueueMoves(t *testing.T) {
	apply := func(now []string, moves []orcaQueueMove) []string {
		got := slices.Clone(now)
		for _, m := range moves {
			i := slices.Index(got, m.id)
			got = slices.Delete(got, i, i+1)
			at := len(got)
			if m.before != "" {
				at = slices.Index(got, m.before)
			}
			got = slices.Insert(got, at, m.id)
		}
		return got
	}
	now := []string{"a", "b", "c", "d", "e", "f"}
	for from := range now {
		for to := range now {
			want := slices.Delete(slices.Clone(now), from, from+1)
			want = slices.Insert(want, to, now[from])
			moves := orcaQueueMoves(now, want)
			if got := apply(now, moves); !slices.Equal(got, want) || len(moves) > 1 || from == to && len(moves) != 0 {
				t.Fatalf("drag %d to %d: %v by %v, want %v", from, to, got, moves, want)
			}
		}
	}
	for range 200 {
		want := slices.Clone(now)
		rand.Shuffle(len(want), func(i, j int) { want[i], want[j] = want[j], want[i] })
		if got := apply(now, orcaQueueMoves(now, want)); !slices.Equal(got, want) {
			t.Fatalf("%v by %v, want %v", got, orcaQueueMoves(now, want), want)
		}
	}
	if moves := orcaQueueMoves(nil, nil); moves != nil {
		t.Fatalf("an empty queue: %v", moves)
	}
}
