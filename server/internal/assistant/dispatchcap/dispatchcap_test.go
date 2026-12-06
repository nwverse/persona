package dispatchcap

import "testing"

func TestEcho(t *testing.T) {
	cases := []struct {
		name             string
		capability, mode string
		want             string
	}{
		{"both", "readonly", "plan", " [capability=readonly, permission_mode=plan]"},
		{"capability only", "workspace", "", " [capability=workspace]"},
		{"mode only", "", "default", " [permission_mode=default]"},
		{"neither", "", "", ""},
		{"trims", "  full ", " bypassPermissions ", " [capability=full, permission_mode=bypassPermissions]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Echo(tc.capability, tc.mode); got != tc.want {
				t.Fatalf("Echo(%q,%q) = %q, want %q", tc.capability, tc.mode, got, tc.want)
			}
		})
	}
}

func TestCallerNamedMode(t *testing.T) {
	for _, mode := range []string{"plan", "default", "acceptEdits", "auto", "dontAsk", "bypassPermissions"} {
		if !CallerNamedMode(mode) {
			t.Errorf("CallerNamedMode(%q) = false, want true", mode)
		}
	}
	for _, mode := range []string{"", "  ", "readonly", "workspace", "bypass", "PLAN", "unknown"} {
		if CallerNamedMode(mode) {
			t.Errorf("CallerNamedMode(%q) = true, want false", mode)
		}
	}
}

func TestFailClosedReadonly(t *testing.T) {
	if !FailClosedReadonly(true) {
		t.Error("prompt-only/unsupported readonly must fail closed")
	}
	if FailClosedReadonly(false) {
		t.Error("strong-enforced readonly must proceed")
	}
}
