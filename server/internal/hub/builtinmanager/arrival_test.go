package builtinmanager

import (
	"context"
	"testing"
	"time"
)

func waitReturns(ctx context.Context, a *Arrival) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		a.Wait(ctx)
		close(done)
	}()
	return done
}

func requireWaiting(t *testing.T, done <-chan struct{}, why string) {
	t.Helper()
	select {
	case <-done:
		t.Fatal(why)
	case <-time.After(50 * time.Millisecond):
	}
}

func requireReturned(t *testing.T, done <-chan struct{}, why string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal(why)
	}
}

// Nothing waits when the hub starts no built-in manager.
func TestArrivalExpectsNothingByDefault(t *testing.T) {
	var zero Arrival
	requireReturned(t, waitReturns(context.Background(), &zero), "the zero Arrival held a request")
	var external Arrival
	external.Expect(false)
	requireReturned(t, waitReturns(context.Background(), &external), "a hub that starts no manager held a request")
}

// Requests wait for the manager's first connection; after it none waits again, even if Expect comes again.
func TestArrivalHoldsRequestsUntilTheManagerConnects(t *testing.T) {
	var a Arrival
	a.Expect(true)
	first, second := waitReturns(context.Background(), &a), waitReturns(context.Background(), &a)
	requireWaiting(t, first, "a request went on before the manager connected")
	a.Arrived()
	requireReturned(t, first, "a request still waited after the manager connected")
	requireReturned(t, second, "a second request still waited after the manager connected")
	a.Expect(true)
	requireReturned(t, waitReturns(context.Background(), &a), "a request waited for a manager that already connected")
}

// A request whose client left stops waiting alone; the others go on waiting.
func TestArrivalWaitEndsWithItsRequest(t *testing.T) {
	var a Arrival
	a.Expect(true)
	ctx, cancel := context.WithCancel(context.Background())
	left, stays := waitReturns(ctx, &a), waitReturns(context.Background(), &a)
	cancel()
	requireReturned(t, left, "a request whose client left kept waiting")
	requireWaiting(t, stays, "the other request stopped waiting with it")
	a.Arrived()
	requireReturned(t, stays, "the other request still waited after the manager connected")
}

// A manager that does not come holds requests only once, for the bound counted from the first wait; then they are
// answered as without the wait.
func TestArrivalGivesUpOnce(t *testing.T) {
	a := Arrival{within: 100 * time.Millisecond}
	a.Expect(true)
	started := time.Now()
	waited := waitReturns(context.Background(), &a)
	time.Sleep(60 * time.Millisecond)
	later := waitReturns(context.Background(), &a)
	requireReturned(t, waited, "the first request waited past the bound")
	requireReturned(t, later, "a later request waited past the first one's bound")
	if took := time.Since(started); took < 100*time.Millisecond {
		t.Fatalf("gave up after %s, before the 100ms bound", took)
	}
	start := time.Now()
	a.Wait(context.Background())
	if took := time.Since(start); took > 50*time.Millisecond {
		t.Fatalf("a request after the bound still waited %s", took)
	}
}
