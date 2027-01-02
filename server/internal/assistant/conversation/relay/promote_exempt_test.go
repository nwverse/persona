package relay

import (
	"testing"
	"time"
)

// An exempt sender (main conversation or direction leader) takes its wake slot
// without consulting the per-sender fanout cap, which it never records against.
func TestQuietWakeExemptTakesSlotWithoutFanout(t *testing.T) {
	w := &quietWake{
		receiver: receiver{b: &Ledger{}, to: "lead3", now: time.Now()},
		sender:   "main",
		exempt:   true,
	}
	next, ok := w.TakeSlot()
	if !ok || !next.IsZero() {
		t.Fatalf("exempt wake must take its slot with zero next time: next=%v ok=%v", next, ok)
	}
}

// The owner's main conversation and a direction leader are exempt by role; an empty sender and ordinary
// conversations stay under the cap.
func TestSenderExemptClassification(t *testing.T) {
	for _, tc := range []struct {
		main, sender string
		leader       bool
		want         bool
	}{
		{main: "main", sender: "main", want: true},
		{main: "main", sender: "lead", leader: true, want: true},
		{main: "main", sender: "fanout-sender", want: false},
		{main: "main", sender: "", want: false},
		{main: "", sender: "main", want: false},
	} {
		if got := SenderExempt(tc.main, tc.sender, tc.leader); got != tc.want {
			t.Fatalf("SenderExempt(%q, %q, %v) = %v, want %v", tc.main, tc.sender, tc.leader, got, tc.want)
		}
	}
}
