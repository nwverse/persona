package autocompact

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type stubPersistence struct{}

func (stubPersistence) RelayStorage() relay.Storage        { return nil }
func (stubPersistence) RelayContext() context.Context      { return context.Background() }
func (stubPersistence) RelayLease() *db.ManagerWriterLease { return nil }
func (stubPersistence) ObserveRelayWrite(error)            {}
func (stubPersistence) Logf(string, ...any)                {}

// TestNilCollaboratorsFailClosed verifies that an unwired or nil-returning Component never panics and fails closed on
// every busy/preemption/interaction gate so automatic compaction cannot fire without verified collaborators.
func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	idle := overThreshold("main")
	queuedPolicy := maincompact.NewPolicy(true, false, 60_000, 400_000)
	turnEndPolicy := maincompact.NewPolicy(true, true, 60_000, 400_000)

	newHost := func(policy maincompact.Policy) *fakeHost {
		return &fakeHost{
			policy:     policy,
			roles:      map[string]string{box + "/main": "main"},
			session:    idle,
			hasSession: true,
			settle:     30 * time.Second,
		}
	}

	for name, build := range map[string]func(Host, *maincompact.Book) *Component{
		"no options": func(h Host, b *maincompact.Book) *Component {
			return New(h, b)
		},
		"nil option and nil getters": func(h Host, b *maincompact.Book) *Component {
			return New(h, b, nil, WithCollaborators(
				func() *relay.Ledger { return nil },
				func() *meetingbook.Hooks { return nil },
				nil,
				func() ports.Devices { return nil },
				nil,
				nil,
			))
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHost(turnEndPolicy)
			b := &maincompact.Book{}
			b.SetNow(func() time.Time { return now })
			c := build(h, b)

			if !c.hasNonPreemptibleQueuedRelay("main") {
				t.Fatal("hasNonPreemptibleQueuedRelay must fail closed (true) without relay ledger")
			}
			if c.queuedFor("main") <= 0 {
				t.Fatal("queuedFor must fail closed (>0) without relay ledger")
			}
			if !c.meetingTurnNow(box, "main") {
				t.Fatal("meetingTurnNow must fail closed (true) without meeting hooks")
			}
			if c.fleetOn() {
				t.Fatal("fleetOn must report false without devices collaborator")
			}
			if !c.HasPendingInteraction(box, "main") {
				t.Fatal("HasPendingInteraction must fail closed (true) without pendingQuestions reader")
			}
			if c.mainAutoCompactSessionIdle(box, idle, queuedPolicy, false) {
				t.Fatal("session idle check must fail closed under queued policy without collaborators")
			}
			if c.mainAutoCompactSessionIdle(box, idle, turnEndPolicy, false) {
				t.Fatal("session idle check must fail closed under turn-end policy without collaborators")
			}
			if c.mainAutoCompactSessionIdle(box, idle, turnEndPolicy, true) {
				t.Fatal("session idle check ignoring relays must still fail closed without meeting hooks or questions")
			}

			c.TurnSettled(ctx, box, "main")
			if wait, hold, tracked := c.BeforeRelay(ctx, box, "main"); wait != 0 || hold || tracked {
				t.Fatalf("BeforeRelay with nil collaborators = %v %v %v, want 0 false false", wait, hold, tracked)
			}
			if len(h.devices) != 0 {
				t.Fatalf("unwired collaborators must never invoke compact, got %+v", h.devices)
			}

			// ObserveSessions finishing a compaction must not panic when schedulePendingSupervision is nil.
			c.schedulePendingSupervision()
			c.ObserveSessions(ctx, box, []string{"main"}, []proto.Session{{
				SessionID:  "main",
				Compaction: &proto.Compaction{State: proto.CompactionDone, StartedAt: now},
			}})
		})
	}

	t.Run("fleet on without pendingInteractions reader fails closed", func(t *testing.T) {
		h := newHost(queuedPolicy)
		c := New(h, &maincompact.Book{}, WithCollaborators(
			nil,
			nil,
			func() []proto.Interaction { return nil },
			func() ports.Devices { return stubDevices{} },
			nil,
			nil,
		))
		if !c.fleetOn() {
			t.Fatal("fleetOn should report true when devices collaborator returns non-nil")
		}
		if !c.HasPendingInteraction(box, "main") {
			t.Fatal("HasPendingInteraction must fail closed (true) when fleet is on but pendingInteractions reader is nil")
		}
	})

	t.Run("nil receiver fails closed without panicking", func(t *testing.T) {
		var c *Component
		if !c.hasNonPreemptibleQueuedRelay("main") || c.queuedFor("main") <= 0 || !c.meetingTurnNow(box, "main") || c.fleetOn() || !c.HasPendingInteraction(box, "main") {
			t.Fatal("nil Component must fail closed on all collaborator checks")
		}
		c.schedulePendingSupervision()
	})
}

func TestWiredRealCollaborators(t *testing.T) {
	// Exercise real meetingbook.Hooks (module off -> false) and real *relay.Ledger (nil store -> empty queue)
	// through WithCollaborators without test hooks.
	disabledHooks := meetingbook.NewHooks(func() bool { return false }, nil)
	ledger := relay.New(relay.Hosts{Persistence: stubPersistence{}}, nil, nil, nil)
	var supervised int
	h := &fakeHost{
		policy:     maincompact.NewPolicy(true, false, 60_000, 400_000),
		roles:      map[string]string{box + "/main": "main"},
		session:    overThreshold("main"),
		hasSession: true,
		settle:     30 * time.Second,
	}
	b := &maincompact.Book{}
	c := New(h, b, WithCollaborators(
		func() *relay.Ledger { return ledger },
		func() *meetingbook.Hooks { return &disabledHooks },
		func() []proto.Interaction { return nil },
		func() ports.Devices { return nil },
		func() []proto.Interaction { return nil },
		func() { supervised++ },
	))
	if c.hasNonPreemptibleQueuedRelay("main") {
		t.Fatal("empty relay ledger should not block preemption")
	}
	if got := c.queuedFor("main"); got != 0 {
		t.Fatalf("empty relay ledger queuedFor = %d, want 0", got)
	}
	if c.meetingTurnNow(box, "main") {
		t.Fatal("disabled meetingbook.Hooks should report no active meeting turn")
	}
	if !c.mainAutoCompactSessionIdle(box, overThreshold("main"), h.policy, false) {
		t.Fatal("idle conversation with real empty collaborators should be idle")
	}
	c.schedulePendingSupervision()
	if supervised != 1 {
		t.Fatalf("schedulePendingSupervision count = %d, want 1", supervised)
	}
}
