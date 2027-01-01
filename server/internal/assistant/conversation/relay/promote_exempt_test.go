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
