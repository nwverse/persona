package reviewgate

import "testing"

func TestCanCloseSpaceConsumedReadonly(t *testing.T) {
	cases := []struct {
		name                                string
		origin, inSpace, readonly, evidence bool
		want                                bool
	}{
		{"space dispatcher consumed readonly with evidence", true, true, true, true, true},
		{"main conversation keeps the owner result gate", true, false, true, true, false},
		{"ordinary conversation keeps the owner result gate", true, false, true, true, false},
		{"reviewer is not the dispatching origin", false, true, true, true, false},
		{"writable task is not on this path", true, true, false, true, false},
		{"no review evidence recorded", true, true, true, false, false},
		{"zero facts refuse", false, false, false, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CanCloseSpaceConsumedReadonly(tc.origin, tc.inSpace, tc.readonly, tc.evidence); got != tc.want {
				t.Fatalf("CanCloseSpaceConsumedReadonly(%v,%v,%v,%v) = %v, want %v",
					tc.origin, tc.inSpace, tc.readonly, tc.evidence, got, tc.want)
			}
		})
	}
}
