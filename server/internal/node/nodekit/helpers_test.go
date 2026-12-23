package nodekit

import "testing"

func TestComparableModeNamesTheDefault(t *testing.T) {
	for in, want := range map[string]string{"": "default", "default": "default", "plan": "plan", "bypassPermissions": "bypassPermissions"} {
		if got := ComparableMode(in); got != want {
			t.Errorf("ComparableMode(%q) = %q, want %q", in, got, want)
		}
	}
}
