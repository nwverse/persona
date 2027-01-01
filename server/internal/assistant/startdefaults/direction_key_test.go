package startdefaults

import "testing"

// The rule's direction list is keyed by the stable id; the root maps the supervisor conversation to it before matching.
func TestDirectionMatchUsesStableID(t *testing.T) {
	match := func(direction string) bool {
		return Matches(nil, "", nil, []string{"x"}, nil, nil, "", "", false, direction, "", "")
	}
	// Class 1: before handoff the conversation and fixed id are equal.
	if !match("x") {
		t.Fatal("the stable id must match the stored rule")
	}
	// Class 2: y now leads the direction whose fixed id is x; the root maps y to x before matching.
	if !match("x") {
		t.Fatal("the mapped fixed id must still match after takeover")
	}
	// Class 3: x leads a new direction with its own fixed id; it must not inherit the old rule.
	if match("dir_seat_3") {
		t.Fatal("a different direction matched the old rule")
	}
}
