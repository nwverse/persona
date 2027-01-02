package assistant

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/startflow"
)

// Until the conversation is live, a cancelled startup kills what it launched, at once when the cancellation came while it
// started; once detached, the end of the RPC that started it kills nothing.
func TestExternalStartupLaunchKillsOnlyUntilDetached(t *testing.T) {
	var owner Owner
	ctx, done := owner.BeginExternalStart(t.Context(), "c1")
	startup := startflow.ExternalStartupOf(ctx)
	var killed atomic.Int32
	killObserved := make(chan struct{}, 2)
	startup.Launched(func() {
		killed.Add(1)
		killObserved <- struct{}{}
	})
	if !owner.ExternalStartPending("c1") {
		t.Fatal("the startup is not pending")
	}
	owner.CancelExternalStarts("c1")
	select {
	case <-killObserved:
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled initialization did not kill its adapter")
	}
	startup.Launched(func() { killed.Add(1) })
	if err := startup.Detach(); !errors.Is(err, context.Canceled) || killed.Load() != 2 {
		t.Fatalf("started across the cancellation = %v, killed %d", err, killed.Load())
	}
	done()
	if owner.ExternalStartPending("c1") {
		t.Fatal("the startup is still pending")
	}

	ctx, done = owner.BeginExternalStart(t.Context(), "c2")
	startup = startflow.ExternalStartupOf(ctx)
	killed.Store(0)
	startup.Launched(func() { killed.Add(1) })
	if err := startup.Detach(); err != nil {
		t.Fatal(err)
	}
	done()
	if owner.ExternalStartPending("c2") {
		t.Fatal("the detached startup is still pending")
	}
	if killed.Load() != 0 {
		t.Fatalf("detached adapter kills = %d", killed.Load())
	}
}

func TestExternalCancelPendingGenerationsAreIndependent(t *testing.T) {
	var owner Owner
	const id = "11111111-2222-4333-8444-555555555555"
	first, finishFirst := owner.BeginExternalStart(t.Context(), id)
	defer finishFirst()
	queued, finishQueued := owner.BeginExternalStart(t.Context(), id)
	defer finishQueued()
	owner.CancelExternalStarts(id)
	if first.Err() == nil || queued.Err() == nil {
		t.Fatal("Stop did not cancel every already-pending send for the session")
	}
	later, finishLater := owner.BeginExternalStart(t.Context(), id)
	defer finishLater()
	finishFirst()
	finishQueued()
	if later.Err() != nil || !owner.ExternalStartPending(id) {
		t.Fatal("an old cancellation or deferred cleanup canceled/deleted the new operation")
	}
	if err := startflow.ExternalStartupOf(later).Detach(); err != nil {
		t.Fatal(err)
	}
	finishLater()
	if owner.ExternalStartPending(id) {
		t.Fatal("completed startup tokens were not released")
	}
}
