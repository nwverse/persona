package sessionexec

import (
	"testing"
)

func TestClassifyStopPaneRecheck(t *testing.T) {
	for _, tc := range []struct {
		name         string
		stillRunning bool
		curPane      string
		paneHasAgent bool
		paneOwner    string
		want         StopPaneCheckOutcome
	}{
		{"same pane confirmed", true, "w1:p1", true, "s1", StopPaneConfirmed},
		{"moved to another pane", true, "w1:p2", false, "", StopPaneChanged},
		{"exited and pane reused by another agent", false, "", true, "s2", StopPaneChanged},
		{"exited and pane bound to another owner", false, "", false, "s2", StopPaneChanged},
		{"exited and pane has another agent without session binding", false, "", true, "", StopPaneChanged},
		{"exited to empty shell", false, "", false, "", StopPaneGone},
		{"exited with stale own binding only", false, "", false, "s1", StopPaneGone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyStopPaneRecheck("s1", "w1:p1", tc.stillRunning, tc.curPane, tc.paneHasAgent, tc.paneOwner)
			if got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}
