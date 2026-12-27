package logicalhistory

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// sessionsProjectionPort runs InOrder work on a single worker like the root Service's fleet queue, and lets a test
// hold the projection (SetSessionsFromNode) open.
type sessionsProjectionPort struct {
	nodeDeltaWritePort

	queue   chan func()
	mu      sync.Mutex
	calls   []string
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	block   bool
}

func newSessionsProjectionPort() *sessionsProjectionPort {
	return &sessionsProjectionPort{
		queue:   make(chan func(), 16),
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
}

func (w *sessionsProjectionPort) releaseProjection() {
	w.once.Do(func() { close(w.release) })
}

func (w *sessionsProjectionPort) runWorker() {
	for fn := range w.queue {
		fn()
	}
}

func (w *sessionsProjectionPort) InOrder(fn func()) {
	w.queue <- fn
}

func (w *sessionsProjectionPort) SetSessionsFromNode(machine string, list []proto.Session, _ time.Time, _ uint64) {
	w.mu.Lock()
	w.calls = append(w.calls, machine)
	w.block = true
	w.mu.Unlock()
	select {
	case w.entered <- struct{}{}:
	default:
	}
	<-w.release
}

func (w *sessionsProjectionPort) callsNow() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.calls...)
}

func sessionsProjectionComponent(t *testing.T, wp *sessionsProjectionPort) *Component {
	t.Helper()
	base := platformtest.NewBase(t)
	st := &sessionsWakeStore{rows: []db.LogicalConversation{{
		MachineID: "server",
		SessionID: "main",
		Segments: []logwire.Segment{{
			ID: "seg-1", Ordinal: 1, MachineID: "server", SessionID: "live", State: "active",
		}},
	}}}
	base.SetStore(&struct {
		*platformtest.MemStore
		ports.LogicalConversationStore
	}{base.MemStore(), st})
	devs := &deltaFakeDevices{byMachine: map[string][]proto.Session{
		"server": {{MachineID: "server", SessionID: "main", Assistant: true, Status: proto.StatusIdle}},
	}}
	wp.devs = devs
	return New(fakeHost{base}, wp)
}

// TestSessionsChangedProjectionLeavesTheEventCaller proves a node's sessions.changed returns as soon as the list is
// invalidated: the logical index read and the assistant projection run on the ordered fleet queue, not on the device
// event worker whose stallWait disconnects the node (#node-event-stall).
func TestSessionsChangedProjectionLeavesTheEventCaller(t *testing.T) {
	wp := newSessionsProjectionPort()
	c := sessionsProjectionComponent(t, wp)
	workerDone := make(chan struct{})
	go func() { wp.runWorker(); close(workerDone) }()
	t.Cleanup(func() { wp.releaseProjection(); close(wp.queue); <-workerDone })

	returned := make(chan struct{})
	go func() {
		c.NodeEvent("server", "sessions.changed", json.RawMessage(`{}`))
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(time.Second):
		t.Fatal("sessions.changed blocked on the projection: the device event worker waits for DB/todo work")
	}

	select {
	case <-wp.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("the queued projection never ran")
	}
}

// TestSessionsChangedProjectionsKeepEventOrder proves two lists handed to one machine are projected in arrival order
// even while the first projection is still blocked, and neither event caller waits for the projection.
func TestSessionsChangedProjectionsKeepEventOrder(t *testing.T) {
	wp := newSessionsProjectionPort()
	c := sessionsProjectionComponent(t, wp)
	workerDone := make(chan struct{})
	go func() { wp.runWorker(); close(workerDone) }()
	t.Cleanup(func() { wp.releaseProjection(); close(wp.queue); <-workerDone })

	firstReturned := make(chan struct{})
	go func() {
		c.NodeEvent("server", "sessions.changed", json.RawMessage(`{}`))
		close(firstReturned)
	}()
	select {
	case <-firstReturned:
	case <-time.After(time.Second):
		t.Fatal("the first sessions.changed blocked on the projection")
	}
	<-wp.entered

	secondReturned := make(chan struct{})
	go func() {
		c.NodeEvent("server", "sessions.changed", json.RawMessage(`{}`))
		close(secondReturned)
	}()
	select {
	case <-secondReturned:
	case <-time.After(time.Second):
		t.Fatal("the second sessions.changed waited for the first projection")
	}

	wp.releaseProjection()
	select {
	case <-wp.entered:
	case <-time.After(2 * time.Second):
		t.Fatalf("queued projections did not both run: %v", wp.callsNow())
	}
	if calls := wp.callsNow(); len(calls) == 2 {
		if calls[0] != "server" || calls[1] != "server" {
			t.Fatalf("projection order changed: %v", calls)
		}
	} else {
		t.Fatalf("queued projections did not both run: %v", calls)
	}
}
