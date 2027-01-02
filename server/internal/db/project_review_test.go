package db

import (
	"testing"
)

// Session ids are only unique on their machine: the same id on two machines is two inputs.
func TestProjectReviewOwnerRelayKeyedBySource(t *testing.T) {
	d, ctx := open(t), t.Context()
	if err := d.SetProjectReviewAppInputs(ctx, "manager", true); err != nil {
		t.Fatal(err)
	}
	for _, machine := range []string{"box", "laptop"} {
		if err := d.RecordProjectReviewOwnerInput(ctx, ProjectReviewOwnerRelay{MessageID: "first-agent:s1", Manager: "manager",
			Machine: machine, Session: "s1"}); err != nil {
			t.Fatal(err)
		}
	}
	pending, err := d.PendingProjectReviewOwners(ctx)
	if err != nil || len(pending) != 2 {
		t.Fatalf("pending = %+v, %v; want both machines' first inputs", pending, err)
	}
	if err := d.AckProjectReviewOwner(ctx, pending[0]); err != nil {
		t.Fatal(err)
	}
	left, err := d.PendingProjectReviewOwners(ctx)
	if err != nil || len(left) != 1 || left[0].Machine == pending[0].Machine {
		t.Fatalf("after acking %s: pending = %+v, %v", pending[0].Machine, left, err)
	}
}

// The relay reads a batch of the managers connected now: another manager's rows are not read, and the batch is bounded.
func TestProjectReviewOwnerRelayReadsManagersBatch(t *testing.T) {
	d, ctx := open(t), t.Context()
	for _, manager := range []string{"here", "away"} {
		if err := d.SetProjectReviewAppInputs(ctx, manager, true); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"m1", "m2", "m3"} {
			if err := d.RecordProjectReviewOwnerInput(ctx, ProjectReviewOwnerRelay{MessageID: id, Manager: manager,
				Machine: "box", Session: manager}); err != nil {
				t.Fatal(err)
			}
		}
	}
	batch, err := d.PendingProjectReviewOwnersOf(ctx, []string{"here"}, 2)
	if err != nil || len(batch) != 2 || batch[0].Manager != "here" || batch[1].Manager != "here" || batch[0].MessageID != "m1" {
		t.Fatalf("batch = %+v, %v; want here's first two", batch, err)
	}
	if none, err := d.PendingProjectReviewOwnersOf(ctx, nil, 200); err != nil || len(none) != 0 {
		t.Fatalf("no managers read %+v, %v", none, err)
	}
}
