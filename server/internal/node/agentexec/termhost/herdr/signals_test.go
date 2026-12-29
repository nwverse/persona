package herdr

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

// A lone event snapshots its host at once: the select that wakes the loop takes the host's only marker (#751: since
// #611 it was then not counted, and an agent turning blocked waited for the slow snapshot, up to 10 s).
func TestALoneEventSnapshotsItsHost(t *testing.T) {
	sig := NewWatcherSignals()
	sigs := map[string]*WatcherSignals{host.Herdr: sig, host.HerdrCore: NewWatcherSignals()}
	sig.Poke(false)
	start := time.Now()
	kicked, ok := NextChange(context.Background(), nil, sigs, time.Time{})
	if !ok || !kicked[host.Herdr] || kicked[host.HerdrCore] || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("kicked %v after %v", kicked, time.Since(start))
	}
}

func TestEventsRequestResubscribeAndClearLive(t *testing.T) {
	e := NewEvents()
	cancelled := 0
	e.SetSubscription("w1:p1", func() { cancelled++ })
	if e.RequestResubscribe("w1:p1") || cancelled != 0 {
		t.Fatal("same panes must keep the subscription")
	}
	if !e.RequestResubscribe("w1:p1 w2:p1") || cancelled != 1 || !e.Resubbed() || e.Panes() != "w1:p1 w2:p1" {
		t.Fatalf("cancelled %d resubbed %v panes %q", cancelled, e.Resubbed(), e.Panes())
	}
	if !e.TakeResubbed() || e.Resubbed() {
		t.Fatal("TakeResubbed must return true once then clear")
	}

	// WatcherID / ClearLive: an older watcher stopping must not clear a newer watcher's liveness.
	w1 := e.WatcherID()
	w2 := e.WatcherID()
	e.SetLive(w1)
	e.SetLive(w2)
	e.ClearLive(w1)
	if !e.IsLive() {
		t.Fatal("stale watcher cleared a newer live watcher")
	}
	e.ClearLive(w2)
	if e.IsLive() {
		t.Fatal("current watcher did not clear liveness")
	}
}

func TestHostDueRules(t *testing.T) {
	sig := NewWatcherSignals()
	now := time.Now()
	if !HostDue(sig, now, false, false) {
		t.Fatal("not-live stream must be due")
	}
	sig.SetLive(sig.WatcherID())
	if HostDue(sig, now, false, false) {
		t.Fatal("live stream with fresh snapshot must not be due")
	}
	if !HostDue(sig, now.Add(-SlowSnapshot), false, false) {
		t.Fatal("slow snapshot interval must make host due")
	}
	if !HostDue(sig, now, true, false) {
		t.Fatal("kicked host must be due")
	}
	if !HostDue(sig, now, false, true) {
		t.Fatal("host with traex spinner must stay due")
	}
}
