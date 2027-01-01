package scan

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
)

func TestProcessesRetainOnlyLiveClaudePanes(t *testing.T) {
	const pane, id = "w:p1", "0c000000-0000-4000-8000-000000000011"
	a := host.Agent{Agent: "claude", PaneID: pane}
	book := panes.SeededForTest(nil, map[string]host.Agent{id: a}, nil)
	var p Processes
	p.Observe(nil, time.Now())
	p.Remember("w:gone", id)

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			p.Observe([]host.Agent{a}, time.Now())
			p.Remember(pane, id)
			p.Prune(book.View())
			if !p.Fresh(pane) || p.Session(pane) != id || p.Session("w:gone") != "" {
				t.Error("lost a live process observation or retained a departed pane")
			}
		})
	}
	wg.Wait()
	p.Reset()
	if p.Session(pane) != "" || !p.Fresh(pane) {
		t.Fatal("an engine change must clear the process identity and preserve the first observation")
	}
}

func TestNamedSessionsRememberOneConcurrentObservation(t *testing.T) {
	const pane, id = "@hidden:w:p1", "0c000000-0000-4000-8000-000000000012"
	var sessions Sessions
	var book panes.PaneBook
	var streams termhost.Streams
	names := []string{"hidden"}
	blocked := sessions.At("", nil)
	blocked.Apply(names, nil, &book, &streams, nil)

	var changes atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			b := sessions.At("", nil)
			if b.Apply(names, nil, &book, &streams, nil) {
				t.Error("the configured names did not change")
			}
			if b.Note(id, "hidden") {
				changes.Add(1)
			}
			if !b.PaneBlocked(pane) || !b.Contains(id, nil) {
				t.Error("a reader missed the blocked pane or its remembered session")
			}
		})
	}
	wg.Wait()
	if changes.Load() != 1 {
		t.Fatalf("remembered the same identity %d times", changes.Load())
	}
	if !blocked.Apply(nil, nil, &book, &streams, nil) || blocked.Contains(id, nil) {
		t.Fatal("unblocking a name must release the remembered session")
	}
}
