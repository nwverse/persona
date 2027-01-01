package permconfirm

import "testing"

func TestModeChangeCallerRestricted(t *testing.T) {
	if ModeChangeCallerRestricted(false, false, false, false, false) {
		t.Fatal("an unrestricted caller must be allowed")
	}
	for _, tc := range []struct {
		name     string
		guest    bool
		waking   bool
		external bool
		tainted  bool
		failed   bool
	}{
		{"guest", true, false, false, false, false},
		{"external watch wake", false, true, false, false, false},
		{"external origin", false, false, true, false, false},
		{"external data turn", false, false, false, true, false},
		{"failed provenance", false, false, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !ModeChangeCallerRestricted(tc.guest, tc.waking, tc.external, tc.tainted, tc.failed) {
				t.Fatal("restriction must block a mode change")
			}
		})
	}
	if ModeChangeCallerDenied == "" {
		t.Fatal("the denial message must be set")
	}
}
