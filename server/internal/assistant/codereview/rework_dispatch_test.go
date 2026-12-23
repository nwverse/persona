package codereview

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestReworkDispatchBindsPendingTurnToTargetSession(t *testing.T) {
	now := time.Now().UTC()
	var r assistantwire.ReworkState
	if !BeginReworkDispatch(&r, now, "worker-sess", "box") {
		t.Fatal("begin dispatch failed")
	}
	if !ReworkDispatchPending(r.ReworkDispatch) {
		t.Fatal("dispatch should be pending")
	}
	workerOK := func() bool { return true }

	// A turn from another session never matches the pending delivery target.
	if MatchReworkTarget(r, "other-sess", func(m string) bool { return m == "box" }, true, now.Add(time.Second), workerOK) {
		t.Fatal("pending turn from a different session matched the delivery target")
	}
	// A turn from another machine is rejected too.
	if MatchReworkTarget(r, "worker-sess", func(m string) bool { return m == "other-box" }, true, now.Add(time.Second), workerOK) {
		t.Fatal("pending turn from a different machine matched")
	}
	// The bound worker session matches.
	if !MatchReworkTarget(r, "worker-sess", func(m string) bool { return m == "box" }, true, now.Add(time.Second), workerOK) {
		t.Fatal("bound worker session should match pending target")
	}
	// A turn earlier than the pending attempt is ignored.
	if MatchReworkTarget(r, "worker-sess", func(m string) bool { return m == "box" }, true, now.Add(-time.Second), workerOK) {
		t.Fatal("turn before dispatch should not match")
	}
}

func TestReworkDispatchJoinsEarlyTurnWithReceipt(t *testing.T) {
	t0 := time.Now().UTC()
	var r assistantwire.ReworkState
	BeginReworkDispatch(&r, t0, "worker-sess", "box")

	early := t0.Add(200 * time.Millisecond)
	if !ObserveReworkTurn(&r, early, true) {
		t.Fatal("early matched turn not observed")
	}
	if !r.ReworkStartedAt.IsZero() {
		t.Fatal("an early pending turn must not stamp ReworkStartedAt before the receipt")
	}
	if r.ReworkDispatch.TurnSeenAt.IsZero() {
		t.Fatal("early turn time must be retained for the receipt to join")
	}

	receipt := t0.Add(500 * time.Millisecond)
	if !ConfirmReworkDispatch(&r, receipt, "worker-sess", "box") {
		t.Fatal("confirm failed")
	}
	if r.ReworkDispatchedAt != receipt || r.ReworkTargetSession != "worker-sess" {
		t.Fatalf("receipt not recorded: %+v", r)
	}
	if !r.ReworkStartedAt.Equal(early) {
		t.Fatalf("receipt did not join the early turn: started=%v want=%v", r.ReworkStartedAt, early)
	}
	if !r.ReworkDispatch.IsZero() {
		t.Fatal("confirm must clear the pending dispatch")
	}
}

func TestReworkDispatchTurnAfterReceiptStampsNow(t *testing.T) {
	now := time.Now().UTC()
	var r assistantwire.ReworkState
	BeginReworkDispatch(&r, now, "worker-sess", "box")
	ConfirmReworkDispatch(&r, now.Add(time.Second), "worker-sess", "box")
	turnAt := now.Add(2 * time.Second)
	if !ObserveReworkTurn(&r, turnAt, true) {
		t.Fatal("post-receipt turn not observed")
	}
	if !r.ReworkStartedAt.Equal(turnAt) {
		t.Fatalf("ReworkStartedAt=%v want %v", r.ReworkStartedAt, turnAt)
	}
}

func TestReworkDispatchCancelDropsPending(t *testing.T) {
	now := time.Now().UTC()
	var r assistantwire.ReworkState
	BeginReworkDispatch(&r, now, "worker-sess", "box")
	if !CancelReworkDispatch(&r) {
		t.Fatal("cancel should clear a pending attempt")
	}
	if ReworkDispatchPending(r.ReworkDispatch) {
		t.Fatal("pending dispatch survived cancel")
	}
	if ConfirmReworkDispatch(&r, now, "worker-sess", "box") {
		t.Fatal("confirm after cancel must fail closed")
	}
}
