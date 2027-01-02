package assistant

import "testing"

// An answer with no revision (an older hub) is never held back, and an equal or newer one goes as it is.
func TestContextOlder(t *testing.T) {
	var owner Owner
	owner.noteTurnRevision("c", 100)
	for _, tc := range []struct {
		rev  int64
		want bool
	}{{0, false}, {99, true}, {100, false}, {101, false}} {
		if got := owner.TurnRevisionOlder("c", tc.rev); got != tc.want {
			t.Errorf("revision %d: older = %v, want %v", tc.rev, got, tc.want)
		}
	}
	if owner.TurnRevisionOlder("other", 1) {
		t.Error("a conversation that has been sent nothing has no newer snapshot")
	}
}
