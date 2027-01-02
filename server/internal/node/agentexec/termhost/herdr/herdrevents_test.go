package herdr

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/tmux"
)

func TestPanesChangedResubscribes(t *testing.T) {
	book := panes.SeededForTest(nil, map[string]host.Agent{"s1": {PaneID: "w1:p1"}}, nil)
	events := NewEvents()
	cancelled := 0
	events.SetSubscription("w1:p1", func() { cancelled++ })
	events.PanesChanged(&book)
	if cancelled != 0 {
		t.Fatal("same panes must keep the subscription")
	}
	book = panes.SeededForTest(nil, map[string]host.Agent{"s1": {PaneID: "w1:p1"}, "s2": {PaneID: "w2:p1"}}, nil)
	events.PanesChanged(&book)
	if cancelled != 1 || !events.Resubbed() || events.Panes() != "w1:p1 w2:p1" {
		t.Fatalf("cancelled %d resubbed %v panes %q", cancelled, events.Resubbed(), events.Panes())
	}
}

func TestHostDue(t *testing.T) {
	w := NewWatchers(host.Herdr, host.HerdrCore)
	herdrSig, _ := w.Signal(host.Herdr)
	coreSig, _ := w.Signal(host.HerdrCore)
	rows := map[string]host.Agent{"s1": {Agent: "claude", PaneID: "w1:p1"}}
	book := panes.SeededForTest(nil, rows, nil)
	due := func(kind string, last time.Time, kicked bool) bool {
		sig, _ := w.Signal(kind)
		return Due(nil, &book, sig, kind, last, kicked)
	}
	now := time.Now()
	// Without a live stream an inventory host is polled every tick.
	if !due(host.Herdr, now, false) {
		t.Fatal("without an event stream herdr is polled every tick")
	}
	herdrSig.SetLive(herdrSig.WatcherID())
	coreSig.SetLive(coreSig.WatcherID())
	if due(host.Herdr, now, false) {
		t.Fatal("with events, a fresh snapshot is enough")
	}
	if !due(host.Herdr, now.Add(-SlowSnapshot), false) {
		t.Fatal("the slow snapshot still runs")
	}
	if !due(host.HerdrCore, now, true) || due(host.Herdr, now, false) {
		t.Fatal("only the kicked host is due")
	}
	// a compatible CLI state lives in the title spinner, which sends no event: its own host stays due, the other one not.
	rows["t1"] = host.Agent{Agent: string(proto.DriverFamilyTraex), PaneID: "herdr-core:t9"}
	book = panes.SeededForTest(nil, rows, nil)
	if due(host.Herdr, now, false) {
		t.Fatal("TRAE CLI in herdr-core must not make herdr poll")
	}
	if !due(host.HerdrCore, now, false) {
		t.Fatal("TRAE CLI in herdr-core keeps it polling")
	}
}

func TestHostsWithoutWatchers(t *testing.T) {
	hosts := host.NewRegistry(termhost.NewTmuxHost(tmux.Client{}))
	due := func(kind string, last time.Time, kicked bool) bool { return Due(hosts, nil, nil, kind, last, kicked) }
	now := time.Now()
	if !due(host.Orca, now, false) || due(host.Tmux, now, false) {
		t.Fatal("poll inventory hosts only")
	}
	if !due(host.Tmux, time.Time{}, false) || !due(host.Tmux, now, true) {
		t.Fatal("passive host lost its initial or requested refresh")
	}
}
