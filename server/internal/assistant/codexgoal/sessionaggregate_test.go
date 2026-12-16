package codexgoal

import "testing"

func L(waiting bool, gen string) Link { return NewLink(waiting, gen) }

func TestAllWaitingAggregatesAllLinkedTasks(t *testing.T) {
	wait := L(true, "wait:a")
	active := L(false, "")
	cases := []struct {
		name  string
		links []Link
		want  bool
	}{
		{"no links false", nil, false},
		{"single waiting", []Link{wait}, true},
		{"all waiting", []Link{wait, L(true, "wait:c")}, true},
		{"one active blocks", []Link{wait, active}, false},
		{"one working blocks", []Link{L(true, "wait:a"), L(false, "")}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := AllWaiting(tc.links); got != tc.want {
				t.Fatalf("AllWaiting = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPauseAllowedAppliesFence(t *testing.T) {
	links := []Link{L(true, "wait:a")}
	if !PauseAllowed(links, false) {
		t.Fatal("all waiting without fence should allow pause")
	}
	if PauseAllowed(links, true) {
		t.Fatal("fenced episode must block pause")
	}
	if PauseAllowed(nil, false) {
		t.Fatal("empty links must not pause")
	}
}

func TestAggregateGeneration(t *testing.T) {
	if got := AggregateGeneration([]Link{L(true, "park:t1")}); got != "park:t1" {
		t.Fatalf("single generation = %q, want bare identity", got)
	}
	two := []Link{L(true, "wait:b"), L(true, "wait:a")}
	g1 := AggregateGeneration(two)
	g2 := AggregateGeneration([]Link{two[1], two[0]})
	if g1 == "" || g1 != g2 || len(g1) < len("session:")+8 {
		t.Fatalf("composite generation unstable/short: %q vs %q", g1, g2)
	}
	if got := AggregateGeneration([]Link{L(true, "wait:a"), L(false, "")}); got != "" {
		t.Fatalf("non-waiting link must yield empty, got %q", got)
	}
	if got := AggregateGeneration([]Link{L(true, "")}); got != "" {
		t.Fatalf("empty generation must yield empty, got %q", got)
	}
}
