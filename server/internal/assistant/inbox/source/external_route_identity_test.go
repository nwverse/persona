package source

import (
	"testing"
	"time"

	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

// The recipient is the direction's current lead conversation; before a handover that conversation spells the same
// text as the stable id, so the unchanged output is identical.
func TestExternalSupervisorDirectionLead(t *testing.T) {
	target := w.ExternalInboxTarget{Kind: w.ExternalTargetDirection, ID: "dir-x"}
	cases := []struct {
		name        string
		lead        string
		found       bool
		ended       bool
		outside     bool
		want        string
		wantOrigin  string
	}{
		{name: "unchanged", lead: "dir-x", found: true, want: "dir-x", wantOrigin: "dir-x"},
		{name: "after takeover", lead: "lead-y", found: true, want: "lead-y", wantOrigin: "lead-y"},
		{name: "ended falls back to main", lead: "", found: false, want: "main", wantOrigin: ""},
		{name: "outside falls back to main", lead: "", found: true, outside: true, want: "main", wantOrigin: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := directionowner.Direction{}
			if tc.ended {
				ended := time.Now().Add(-time.Hour)
				d.EndedAt = &ended
			}
			if tc.outside {
				d.Outside = &directionowner.DirectionOutside{SessionID: "out"}
			}
			facts := NewExternalRouteFacts("main", todobook.Todo{}, false, false, d, tc.found, tc.lead)
			got, proceed := ExternalSupervisorID(target, facts)
			if !proceed || got != tc.want {
				t.Fatalf("got %q proceed=%v, want %q", got, proceed, tc.want)
			}
			if got := ExternalFeedConversation(target, "", false, "main", tc.lead); got != tc.want {
				t.Fatalf("feed conversation = %q, want %q", got, tc.want)
			}
			if got := ExternalTodoOrigin(tc.lead, d.Outside != nil); got != tc.wantOrigin {
				t.Fatalf("todo origin = %q, want %q", got, tc.wantOrigin)
			}
		})
	}
}

// x handed dir-x to y and now leads dir-z. The old direction still delivers to y; reading the number x must not route
// to x's new direction.
func TestExternalSupervisorSameNameDoesNotCross(t *testing.T) {
	for _, tc := range []struct {
		target w.ExternalInboxTarget
		lead   string
		want   string
	}{
		{w.ExternalInboxTarget{Kind: w.ExternalTargetDirection, ID: "dir-x"}, "lead-y", "lead-y"},
		{w.ExternalInboxTarget{Kind: w.ExternalTargetDirection, ID: "dir-z"}, "lead-x", "lead-x"},
	} {
		facts := NewExternalRouteFacts("main", todobook.Todo{}, false, false, directionowner.Direction{}, true, tc.lead)
		got, _ := ExternalSupervisorID(tc.target, facts)
		if got != tc.want {
			t.Fatalf("%s -> %q, want %q", tc.target.ID, got, tc.want)
		}
	}
}

func TestExternalTodoTargetMissingStopsDelivery(t *testing.T) {
	target := w.ExternalInboxTarget{Kind: w.ExternalTargetTodo, ID: "todo-1"}
	facts := NewExternalRouteFacts("main", todobook.Todo{}, false, false, directionowner.Direction{}, false, "")
	if _, proceed := ExternalSupervisorID(target, facts); proceed {
		t.Fatal("a missing to-do must not resolve to a supervisor")
	}
}
