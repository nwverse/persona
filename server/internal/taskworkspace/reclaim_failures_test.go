package taskworkspace

import (
	"encoding/json"
	"testing"
	"time"
)

func TestReclaimDeadLetter(t *testing.T) {
	closed := time.Now().UTC()
	r := Record{State: "ready", ReclaimError: Failure("inspection_failed", ReclaimMethod, "op", "repo", "checkout")}
	r.ReclaimError.Reason = "timeout"
	for i := 1; i <= reclaimFailureLimit; i++ {
		r.TrackReclaimResult(closed)
		if r.ReclaimPaused(closed) != (i == reclaimFailureLimit) {
			t.Fatalf("attempt %d", i)
		}
	}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var saved Record
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	if !saved.ReclaimPaused(closed) || saved.ReclaimError.Path != "checkout" || saved.ReclaimError.Reason != "timeout" || saved.State != "ready" {
		t.Fatalf("lost diagnostic: %s", data)
	}
	saved.ReclaimClaim = &ReclaimClaim{Attempt: 1}
	if saved.ReclaimPaused(closed) {
		t.Fatal("pending claim must reconcile")
	}
	saved.ReclaimClaim = nil
	next := closed.Add(time.Hour)
	if saved.ReclaimPaused(next) {
		t.Fatal("new completion paused")
	}
	saved.TrackReclaimResult(next)
	if saved.ReclaimFailures.Count != 1 {
		t.Fatal(saved.ReclaimFailures)
	}
	saved.ReclaimError = nil
	saved.TrackReclaimResult(next)
	if saved.ReclaimFailures != nil {
		t.Fatal("success retained failures")
	}
}
