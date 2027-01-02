package startflow

import "testing"

func TestCleanStartGoal(t *testing.T) {
	if got := CleanGoal("  tests pass\n and\tthe PR is merged  "); got != "tests pass and the PR is merged" {
		t.Fatalf("%q", got)
	}
	if got := CleanGoal(" \n "); got != "" {
		t.Fatalf("%q", got)
	}
}
