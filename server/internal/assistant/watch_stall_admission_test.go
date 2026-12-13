package assistant

import (
	"strings"
	"testing"
	"time"
)

func TestReadParkRejectsMaxWaitNotShorterThanUntil(t *testing.T) {
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	watch := &parkWatch{Machine: "box", Command: "ci-job status", Trigger: "changed", MaxWaitS: 2 * 3600}
	evidence := &ParkEvidence{Kind: "watch", Target: "ci-replay", Wake: "done", NextActor: nextActorExternal, Watch: watch}

	// until "1h" is shorter than the 2h max wait: rejected.
	if _, err := readPark("wait for replay", "1h", parkExternalEvent, evidence, now); err == nil ||
		!strings.Contains(err.Error(), "max_wait_s") {
		t.Fatalf("expected max_wait/until error, got %v", err)
	}

	// A longer until admits the same max wait.
	ok := *watch
	watch2 := ok
	watch2.MaxWaitS = 3600
	if _, err := readPark("wait for replay", "2h", parkExternalEvent,
		&ParkEvidence{Kind: "watch", Target: "ci-replay", Wake: "done", NextActor: nextActorExternal, Watch: &watch2}, now); err != nil {
		t.Fatalf("max_wait shorter than until should admit: %v", err)
	}

	// Equal bounds are rejected: the until deadline owns the wake.
	watch3 := ok
	watch3.MaxWaitS = 3600
	if _, err := readPark("wait for replay", "1h", parkExternalEvent,
		&ParkEvidence{Kind: "watch", Target: "ci-replay", Wake: "done", NextActor: nextActorExternal, Watch: &watch3}, now); err == nil {
		t.Fatal("equal max_wait and until must be rejected")
	}
}
