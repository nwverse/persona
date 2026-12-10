package dispatchguard

import (
	"errors"
	"testing"
	"time"
)

func TestWakeBookRetryBudgetAndParkGeneration(t *testing.T) {
	var b WakeBook
	b.RememberPark("box", "s1", "park-1")
	if got := b.Generation("box", "s1"); got != "wake:park-1" {
		t.Fatalf("generation = %q", got)
	}
	generation := b.RetryGeneration("box", "s1")
	b.Save("box", "s1", generation, 3, true, errors.New("dialog open"))
	if got := b.RetryGeneration("box", "s1"); got == generation {
		t.Fatal("a later explicit wake reused the exhausted failure")
	} else if got != generation+":retry2" {
		t.Fatalf("new generation = %q", got)
	}
	if got := b.Generation("box", "s1"); got != generation+":retry2" {
		t.Fatalf("current generation = %q", got)
	}
	b.Save("box", "s1", generation+":retry2", 1, true, nil)
	if got := b.RetryGeneration("box", "s1"); got != generation+":retry2" {
		t.Fatalf("successful wake generation changed to %q", got)
	}
	b.RememberPark("box", "s1", "park-2")
	if got := b.Generation("box", "s1"); got != "wake:park-2" {
		t.Fatalf("new park generation = %q", got)
	}
}

func TestWakeRequiredOnlyForParkOrPausedGoal(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		waiting, known, paused bool
		want                   bool
	}{
		{"ordinary active send", false, false, false, false},
		{"missing goal metadata", false, false, false, false},
		{"structured wait", true, false, false, true},
		{"review already woke", false, true, false, true},
		{"node says paused", false, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := WakeRequired(tc.waiting, tc.known, tc.paused); got != tc.want {
				t.Fatalf("WakeRequired = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestWakeBookSerializesAgentsIndependently(t *testing.T) {
	var b WakeBook
	unlock := b.Lock("box", "s1")
	other := make(chan struct{})
	go func() {
		b.Lock("box", "s2")()
		close(other)
	}()
	select {
	case <-other:
	case <-time.After(time.Second):
		t.Fatal("another Agent was blocked")
	}
	unlock()
}
