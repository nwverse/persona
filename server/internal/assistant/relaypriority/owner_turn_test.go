package relaypriority

import "testing"

func TestOwnerTurnPreemptAllowed(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		guardOn, active, authz bool
		want                   bool
	}{
		{"no active turn always allowed", false, false, false, true},
		{"legacy off blocks unauthorized", false, true, false, false},
		{"legacy off allows owner quote", false, true, true, true},
		{"guard on blocks even owner quote", true, true, true, false},
		{"guard on blocks unauthorized", true, true, false, false},
		{"guard on inactive turn allowed", true, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := OwnerTurnPreemptAllowed(tc.guardOn, tc.active, tc.authz); got != tc.want {
				t.Fatalf("OwnerTurnPreemptAllowed(%v,%v,%v)=%v want %v",
					tc.guardOn, tc.active, tc.authz, got, tc.want)
			}
		})
	}
}

func TestSuppressInterject(t *testing.T) {
	for _, tc := range []struct {
		name             string
		guardOn, active  bool
		interject, owner bool
		want             bool
	}{
		{"machine relay suppressed", true, true, true, false, true},
		{"owner card answer kept", true, true, true, true, false},
		{"guard off keeps interject", false, true, true, false, false},
		{"inactive turn keeps interject", true, false, true, false, false},
		{"no interject nothing to suppress", true, true, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SuppressInterject(tc.guardOn, tc.active, tc.interject, tc.owner); got != tc.want {
				t.Fatalf("SuppressInterject=%v want %v", got, tc.want)
			}
		})
	}
}
