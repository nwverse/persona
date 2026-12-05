package seam_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
)

// Loops starts every module's loops, each on a goroutine of its own, and returns at once: each runs until the context
// it was handed ends. Registering one starts nothing.
func TestLoopsRunUntilTheirContextEnds(t *testing.T) {
	var mu sync.Mutex
	var started []string
	ended := make(chan string, 3)
	loop := func(name string) seam.Loop {
		return seam.NewLoop(name, func(ctx context.Context) {
			mu.Lock()
			started = append(started, name)
			mu.Unlock()
			<-ctx.Done()
			ended <- name
		})
	}
	reg := newPorts().registry()
	reg.Register(named("knowledge", func(k seam.Kernel) {
		k.Loop(loop("archive"))
		k.Loop(loop("history"))
	}))
	reg.Register(named("inbox", func(k seam.Kernel) { k.Loop(loop("archive")) })) // another module's name is its own
	reg.Seal()
	mu.Lock()
	if len(started) != 0 {
		t.Errorf("registering started %v", started)
	}
	mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	reg.Loops(ctx) // returns while the loops run
	cancel()
	var got []string
	for range 3 {
		select {
		case name := <-ended:
			got = append(got, name)
		case <-time.After(10 * time.Second):
			t.Fatalf("the loops did not end with their context: %v ended", got)
		}
	}
	slices.Sort(got)
	if want := []string{"archive", "archive", "history"}; !slices.Equal(got, want) {
		t.Errorf("loops that ran: %v, want %v", got, want)
	}
}

// A loop has a name of [a-z0-9-] and a function; a module names each of its loops once, and none is added after Seal.
func TestLoopNamesAndRegistration(t *testing.T) {
	run := func(context.Context) {}
	raises(t, "seam.NewLoop: a loop name is not empty", func() { seam.NewLoop("", run) })
	raises(t, `seam.NewLoop: "Archive" has a character outside [a-z0-9-]`, func() { seam.NewLoop("Archive", run) })
	raises(t, `seam.NewLoop: "history import" has a character outside [a-z0-9-]`, func() { seam.NewLoop("history import", run) })
	raises(t, `seam.NewLoop: "archive" has no function`, func() { seam.NewLoop("archive", nil) })
	var kept seam.Kernel
	reg := newPorts().registry()
	reg.Register(named("knowledge", func(k seam.Kernel) {
		kept = k
		k.Loop(seam.NewLoop("archive", run))
		raises(t, `seam.Kernel.Loop: module "knowledge" has a loop "archive" already`, func() { k.Loop(seam.NewLoop("archive", run)) })
		raises(t, "seam.Kernel.Loop: a Loop comes from NewLoop", func() { k.Loop(seam.Loop{}) })
	}))
	reg.Seal()
	raises(t, "seam.Kernel.Loop: the registry is sealed", func() { kept.Loop(seam.NewLoop("history", run)) })
	var k seam.Kernel
	raises(t, "seam.Kernel.Loop: a Kernel comes from Registry.Register", func() { k.Loop(seam.NewLoop("history", run)) })
	var none *seam.Registry
	raises(t, "seam.Registry.Loops: a Registry comes from NewRegistry", func() { none.Loops(context.Background()) })
}
