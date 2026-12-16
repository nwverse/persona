package codexgoal

import "testing"

func L(waiting bool, gen string) Link { return NewLink(waiting, gen) }

func TestSessionPauseAllowedAggregatesAllLinkedTasks(t *testing.T) {
	wait := L(true, "wait:a")
	active := L(false, "")
	working := L(false, "")
	fencedWait := L(true, "wait:b")

	cases := []struct {
		name  string
		links []Link
		want  bool
	}{
		{"no links never pauses", nil, false},
		{"single waiting pauses", []Link{wait}, true},
		{"all waiting pauses", []Link{wait, L(true, "wait:c")}, true},
		{"one active blocks", []Link{wait, active}, false},
		{"one working blocks", []Link{L(true, "wait:a"), working}, false},
		{"just woken non-waiting blocks", []Link{wait, L(false, "")}, false},
		{"fenced wait still waiting but fence handled at caller", []Link{wait, fencedWait}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := SessionPauseAllowed(tc.links); got != tc.want {
				t.Fatalf("SessionPauseAllowed = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAggregateWaitGeneration(t *testing.T) {
	one := []Link{L(true, "park:t1")}
	if got := AggregateWaitGeneration(one); got != "park:t1" {
		t.Fatalf("single generation = %q, want bare identity", got)
	}
	two := []Link{L(true, "wait:b"), L(true, "wait:a")}
	g1 := AggregateWaitGeneration(two)
	g2 := AggregateWaitGeneration([]Link{two[1], two[0]})
	if g1 == "" || g1 != g2 {
		t.Fatalf("composite generation unstable: %q vs %q", g1, g2)
	}
	if len(g1) < len("session:")+8 {
		t.Fatalf("composite generation too short: %q", g1)
	}
	if got := AggregateWaitGeneration([]Link{L(true, "wait:a"), L(false, "")}); got != "" {
		t.Fatalf("non-waiting link must yield empty generation, got %q", got)
	}
	if got := AggregateWaitGeneration([]Link{L(true, "")}); got != "" {
		t.Fatalf("empty generation must yield empty, got %q", got)
	}
}
