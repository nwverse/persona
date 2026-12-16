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

func TestRelayInterjectParam(t *testing.T) {
	for _, tc := range []struct {
		name               string
		interject, owner   bool
		guardOn, active    bool
		wantValue, wantSet bool
	}{
		{"interject with guard off set true", true, false, false, true, true, true},
		{"suppressed relay gets explicit false under guard", true, false, true, true, false, true},
		{"ordinary relay under guard gets explicit false to block legacy fallback", false, false, true, true, false, true},
		{"guard off leaves param unset for legacy fallback", false, false, false, true, false, false},
		{"inactive turn leaves param unset", false, false, true, false, false, false},
		{"owner answer keeps explicit interject", true, true, true, true, true, true},
		{"owner non-interject answer stays unset", false, true, true, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, set := RelayInterjectParam(tc.interject, tc.owner, tc.guardOn, tc.active)
			if v != tc.wantValue || set != tc.wantSet {
				t.Fatalf("RelayInterjectParam()=(%v,%v) want (%v,%v)", v, set, tc.wantValue, tc.wantSet)
			}
		})
	}
}
