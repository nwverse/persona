package codexgoal

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestDesiredTransition(t *testing.T) {
	cases := []struct {
		name       string
		status     string
		waiting    bool
		pauseOwned bool
		want       string
		ok         bool
	}{
		{"waiting active pauses", proto.GoalActive, true, false, "pause", true},
		{"waiting paused stays", proto.GoalPaused, true, false, "", false},
		{"user pause is not resumed", proto.GoalPaused, false, false, "", false},
		{"guard pause resumes after wake", proto.GoalPaused, false, true, "resume", true},
		{"active after manual resume untouched", proto.GoalActive, false, true, "", false},
		{"missing goal absent", "", true, false, "", false},
		{"blocked is Codex owned", proto.GoalBlocked, true, false, "", false},
		{"complete is Codex owned", proto.GoalComplete, true, false, "", false},
		{"usage limit owned", proto.GoalUsageLimited, true, false, "", false},
		{"budget limit owned", proto.GoalBudgetLimited, true, false, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := DesiredTransition(tc.status, tc.waiting, tc.pauseOwned)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("transition(%q,%v,%v)=(%q,%v), want (%q,%v)", tc.status, tc.waiting, tc.pauseOwned, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestNormalizeStatus(t *testing.T) {
	if got := NormalizeStatus("usageLimited"); got != proto.GoalUsageLimited {
		t.Fatalf("usageLimited = %q", got)
	}
	if got := NormalizeStatus("budgetLimited"); got != proto.GoalBudgetLimited {
		t.Fatalf("budgetLimited = %q", got)
	}
}

func TestTextCode(t *testing.T) {
	if got := TextCode("terminal finished"); got != "terminal_finished" {
		t.Fatalf("terminal code = %q", got)
	}
	if got := TextCode("cannot update goal: no goal exists"); got != "no_goal" {
		t.Fatalf("no goal code = %q", got)
	}
	if got := TextCode("thread 01a2 not found"); got != "thread_not_found" {
		t.Fatalf("thread code = %q", got)
	}
	if got := TextCode("another message is being typed"); got != "" {
		t.Fatalf("transient code = %q", got)
	}
}
