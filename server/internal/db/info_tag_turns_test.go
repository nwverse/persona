package db

import (
	"testing"
	"time"
)

// A conversation waits from its first uncovered turn end until a tagging covers it with no turn ending meanwhile; the
// seq it covered through never goes back.
func TestInfoTagTurns(t *testing.T) {
	d, ctx := open(t), t.Context()
	if _, found, err := d.InfoTagTurnsOf(ctx, "conv-a"); err != nil || found {
		t.Fatalf("a conversation never tagged: found %v, %v", found, err)
	}
	if err := d.InfoTagTurnEnded(ctx, "conv-a", "node-a", time.Now()); err != nil {
		t.Fatal(err)
	}
	first, _, err := d.InfoTagTurnsOf(ctx, "conv-a")
	if err != nil || first.MachineID != "node-a" || first.Ends != 1 || first.PendingSince.IsZero() || first.Through != 0 {
		t.Fatalf("after a turn end: %+v %v", first, err)
	}
	if err := d.InfoTagTurnEnded(ctx, "conv-a", "", time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	// A tagging that read the turns at the first end does not clear the wait the second one started.
	if err := d.InfoTagCovered(ctx, "conv-a", 12, first.Ends, true); err != nil {
		t.Fatal(err)
	}
	row, _, _ := d.InfoTagTurnsOf(ctx, "conv-a")
	if row.Through != 12 || row.Ends != 2 || !row.PendingSince.Equal(first.PendingSince) || row.MachineID != "node-a" {
		t.Fatalf("a turn ended while tagging: %+v", row)
	}
	pending, err := d.InfoTagPending(ctx, 10)
	if err != nil || len(pending) != 1 || pending[0].SessionID != "conv-a" || pending[0].MachineID != "node-a" {
		t.Fatalf("pending: %+v %v", pending, err)
	}
	// Partial progress moves the seq on and keeps the wait; a tagging read at the latest end clears it.
	if err := d.InfoTagCovered(ctx, "conv-a", 20, row.Ends, false); err != nil {
		t.Fatal(err)
	}
	if row, _, _ = d.InfoTagTurnsOf(ctx, "conv-a"); row.Through != 20 || row.PendingSince.IsZero() {
		t.Fatalf("partial progress: %+v", row)
	}
	if err := d.InfoTagCovered(ctx, "conv-a", 18, row.Ends, true); err != nil {
		t.Fatal(err)
	}
	if row, _, _ = d.InfoTagTurnsOf(ctx, "conv-a"); row.Through != 20 || !row.PendingSince.IsZero() {
		t.Fatalf("settled: %+v", row)
	}
	if pending, err := d.InfoTagPending(ctx, 10); err != nil || len(pending) != 0 {
		t.Fatalf("nothing waits: %+v %v", pending, err)
	}
	// A tagging of a conversation no turn end was counted for keeps its seq all the same.
	if err := d.InfoTagCovered(ctx, "conv-b", 7, 0, true); err != nil {
		t.Fatal(err)
	}
	if row, found, _ := d.InfoTagTurnsOf(ctx, "conv-b"); !found || row.Through != 7 || !row.PendingSince.IsZero() {
		t.Fatalf("covered with no turn end: %+v", row)
	}
}
