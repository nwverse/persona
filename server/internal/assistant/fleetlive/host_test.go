package fleetlive

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/donealert"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeHost is the component's Host in its tests: the platform's fake, one machine "mac" listing sessions, the cards
// in cards (told: told), and mutes by session id. Collaborators are unwired by default (fleet off, no hub or devices).
type fakeHost struct {
	*platformtest.FakeBase
	sessions   []proto.Session
	cards      []proto.Interaction
	told       map[string]bool
	muted      map[string]bool
	pruned     int
	countsSeen []assistantwire.CountsView
	traysSeen  int
}

func (h *fakeHost) ReadRound() RoundReader { return h }

func (h *fakeHost) DecoratedInto(machine string, buf []proto.Session) []proto.Session {
	return append(buf[:0], h.sessions...)
}

func (*fakeHost) FleetMachines() []Machine { return []Machine{NewMachine("mac", "Mac")} }

func (h *fakeHost) MutedAs(_, sessionID, _ string) bool { return h.muted[sessionID] }

func (h *fakeHost) PruneRemovedFoldMachines() { h.pruned++ }

func (h *fakeHost) TellCounts(v assistantwire.CountsView) {
	h.countsSeen = append(h.countsSeen, v)
}

func (h *fakeHost) TellTrays(_, _ []Input, _ []proto.Interaction) {
	h.traysSeen++
}

func (h *fakeHost) VisiblePendingCards() ([]proto.Interaction, map[string]bool) {
	return h.cards, h.told
}

var _ Host = (*fakeHost)(nil)

// The component is made from a Host alone, and reads the fleet through it: the card of an agent that needs the user,
// told, is what Persona Link's summary rings for, unless the user muted the agent; a card of an agent the machine no
// longer lists is not; and every look prunes the folds of machines that went.
func TestNewTakesNoService(t *testing.T) {
	at := time.Date(2026, 11, 9, 7, 0, 0, 0, time.UTC)
	card := proto.Interaction{ID: "ix-1", MachineID: "mac", SessionID: "s-1", Kind: proto.IxQuestion, CreatedAt: at}
	h := &fakeHost{
		FakeBase: platformtest.NewBase(t),
		sessions: []proto.Session{{MachineID: "mac", SessionID: "s-1", State: proto.StateNeedsYou, UpdatedAt: at}},
		cards:    []proto.Interaction{card},
		told:     map[string]bool{"ix-1": true},
		muted:    map[string]bool{},
	}
	c := New(h)
	if !c.LinkCovers(card) {
		t.Fatal("the told card of an agent that needs the user is not what Persona Link's summary rings for")
	}
	h.muted["s-1"] = true
	if c.LinkCovers(card) {
		t.Fatal("Persona Link's summary rings for a muted agent's card")
	}
	h.muted["s-1"] = false
	h.sessions = nil
	if c.LinkCovers(card) {
		t.Fatal("Persona Link's summary rings for a card of an agent its machine no longer lists")
	}
	if h.pruned != 3 {
		t.Fatalf("pruned the removed machines' folds %d times in 3 looks", h.pruned)
	}
	c.LiveChanged(true) // the fleet is off: nothing to tell, nothing to wait for
}

// A task changes between machine reads. The next round must reflect the change
// even with the same kept arrays. The current round uses one ownership view for
// both lists and the ambient cards.
type changingHost struct {
	*fakeHost
	closed bool
	reads  int
}

func (*changingHost) FleetMachines() []Machine {
	return []Machine{NewMachine("first", "First"), NewMachine("second", "Second")}
}

func (h *changingHost) ReadRound() RoundReader {
	h.reads++
	return changingRead{h, h.closed}
}

type changingRead struct {
	host   *changingHost
	closed bool
}

func (r changingRead) DecoratedInto(machine string, buf []proto.Session) []proto.Session {
	if machine == "first" {
		r.host.closed = !r.host.closed
	}
	row := proto.Session{MachineID: machine, SessionID: "agent", State: proto.StateIdle}
	if !r.closed {
		row.State = proto.StateNeedsYou
	}
	return append(buf[:0], row)
}

func (r changingRead) VisiblePendingCards() ([]proto.Interaction, map[string]bool) {
	if r.closed {
		return nil, nil
	}
	return r.host.VisiblePendingCards()
}

func TestRoundReadsOneOwnershipView(t *testing.T) {
	h := &changingHost{fakeHost: &fakeHost{
		FakeBase: platformtest.NewBase(t),
		cards:    []proto.Interaction{{ID: "card", MachineID: "second", SessionID: "agent", Kind: proto.IxQuestion}},
		told:     map[string]bool{"card": true},
	}}
	c := New(h)
	kept := map[string][]proto.Session{}
	for i, want := range []string{proto.StateNeedsYou, proto.StateIdle, proto.StateNeedsYou} {
		agents, cards, told := c.fleetInputsInto(kept)
		if h.reads != i+1 || len(agents) != 2 {
			t.Fatalf("round %d: %d reads to date, %d agents", i, h.reads, len(agents))
		}
		for _, a := range agents {
			if a.Session.State != want {
				t.Fatalf("round %d, %s: state %q, want %q", i, a.Machine, a.Session.State, want)
			}
		}
		if (len(cards) == 1) != (want == proto.StateNeedsYou) || told["card"] != (want == proto.StateNeedsYou) {
			t.Fatalf("round %d: cards %v told %v, want %q", i, cards, told, want)
		}
	}
}

type stubHub struct {
	ports.Hub
	tells   atomic.Int32
	onFirst func()
}

func (h *stubHub) Tell(event string, _ any) error {
	if event == assistantwire.EventFleetLive {
		if h.tells.Add(1) == 1 && h.onFirst != nil {
			h.onFirst()
		}
	}
	return nil
}

type stubDisplayPrefs bool

func (p stubDisplayPrefs) HideAgentIntroducedUnread(context.Context) bool { return bool(p) }

type stubDevices struct {
	ports.Devices
	usage     assistantwire.UsageSummary
	summaries map[string]devices.Summary
	attns     *atomic.Int32
}

func (d stubDevices) Usage() assistantwire.UsageSummary { return d.usage }
func (d stubDevices) SetAttention(link.Attention) {
	if d.attns != nil {
		d.attns.Add(1)
	}
}
func (d stubDevices) Summary(id string) (devices.Summary, bool) {
	s, ok := d.summaries[id]
	return s, ok
}

func liveOpts(hub ports.Hub, devs ports.Devices) Option {
	return WithCollaborators(
		func() ports.Devices { return devs },
		func() ports.Hub { return hub },
		nil,
		nil,
		nil,
		nil,
	)
}

// A forced LiveChanged(true) arriving while Hub().Tell is in flight must not be erased when
// that Tell returns, so the reconnected hub still receives the next identical EventFleetLive.
func TestTellLiveForceDuringInFlightTellResendsToReconnectedHub(t *testing.T) {
	hub := &stubHub{}
	h := &fakeHost{FakeBase: platformtest.NewBase(t)}
	c := New(h, liveOpts(hub, stubDevices{}))
	hub.onFirst = func() { c.LiveChanged(true) }

	st := assistantwire.FleetState{Phase: assistantwire.FleetPhaseWorking, Working: 1}
	c.tellLive(st)
	c.tellLive(st)
	if got := hub.tells.Load(); got != 2 {
		t.Fatalf("EventFleetLive tells = %d, want 2 after concurrent LiveChanged(true)", got)
	}
}

// Canceling Loop's context during the 100 ms signal debounce must stop immediately without
// waiting out the sleep or running an extra fleet round after shutdown.
func TestLoopStopsPromptlyWhenCanceledDuringSignalDebounce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub := &stubHub{}
		h := &fakeHost{
			FakeBase: platformtest.NewBase(t),
			sessions: []proto.Session{{MachineID: "mac", SessionID: "s-1", State: proto.StateWorking}},
		}
		c := New(h, liveOpts(hub, stubDevices{}))
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			c.Loop(ctx)
		}()
		synctest.Wait()

		c.LiveChanged(false)
		<-time.After(50 * time.Millisecond)
		canceledAt := time.Now()
		cancel()
		<-done

		if waited := time.Since(canceledAt); waited != 0 {
			t.Fatalf("Loop waited %v past cancellation", waited)
		}
		if got := hub.tells.Load(); got != 0 {
			t.Fatalf("Loop sent %d EventFleetLive messages after cancellation, want 0", got)
		}
	})
}

// TestNilCollaboratorsFailClosed verifies that every direct collaborator wired via WithCollaborators
// fails closed without panicking when omitted or returning nil.
func TestNilCollaboratorsFailClosed(t *testing.T) {
	t.Run("unwired_and_nil_returning_collaborators", func(t *testing.T) {
		cases := []struct {
			name string
			opts []Option
		}{
			{name: "no_options"},
			{name: "nil_option", opts: []Option{nil}},
			{name: "all_nil_args", opts: []Option{WithCollaborators(nil, nil, nil, nil, nil, nil)}},
			{name: "nil_returning_getters", opts: []Option{WithCollaborators(
				func() ports.Devices { return nil },
				func() ports.Hub { return nil },
				func() DisplayPrefs { return nil },
				nil,
				nil,
				nil,
			)}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				at := time.Date(2026, 11, 9, 7, 0, 0, 0, time.UTC)
				h := &fakeHost{
					FakeBase: platformtest.NewBase(t),
					sessions: []proto.Session{{MachineID: "mac", SessionID: "s-1", State: proto.StateWorking, UpdatedAt: at}},
				}
				c := New(h, tc.opts...)

				// Fleet is off when devices is nil: LiveChanged is a safe no-op and does not enqueue a signal.
				c.LiveChanged(true)
				select {
				case <-c.book.ch():
					t.Fatal("LiveChanged signaled with nil devices")
				default:
				}

				// tellLive is a safe no-op when hub is nil and must not mark sent.
				c.tellLive(assistantwire.FleetState{Phase: assistantwire.FleetPhaseWorking, Working: 1})
				if c.book.sent != "" {
					t.Fatalf("tellLive marked sent=%q with nil hub", c.book.sent)
				}

				// fleetStats returns empty stats without panicking when devices is nil.
				if st := c.fleetStats(); st.TPM != 0 || st.Tokens != 0 || st.Requests != 0 || len(st.Loads) != 0 {
					t.Fatalf("fleetStats with nil devices = %+v, want zero", st)
				}

				// hideAgentIntroducedUnread defaults to false when agentPrefs is nil.
				if c.hideAgentIntroducedUnread(context.Background()) {
					t.Fatal("hideAgentIntroducedUnread = true with nil agentPrefs, want false")
				}

				// todoCounts defaults to None when unwired.
				if got := c.todoCounts(); !got.IsNone() {
					t.Fatalf("todoCounts = %v, want None", got)
				}

				// turnStart returns zero time when turns book is nil.
				if got := c.turnStart("mac/s-1"); !got.IsZero() {
					t.Fatalf("turnStart = %v, want zero", got)
				}

				// fleetInputs succeeds cleanly with zero TurnStart.
				agents, _, _ := c.fleetInputs()
				if len(agents) != 1 || !agents[0].TurnStart.IsZero() {
					t.Fatalf("fleetInputs = %+v, want 1 agent with zero TurnStart", agents)
				}

				// Loop tick completes cleanly without panicking when devices and hub are nil.
				// Use a fresh Component inside synctest so book.signal is created within the bubble.
				synctest.Test(t, func(t *testing.T) {
					loopComp := New(h, tc.opts...)
					stop := runLoop(loopComp)
					advance(15 * time.Second)
					stop()
				})
				if len(h.countsSeen) != 1 || h.countsSeen[0].Counts.TodosNeedsYou != nil {
					t.Fatalf("countsSeen = %+v, want 1 view with nil TodosNeedsYou", h.countsSeen)
				}
				if h.traysSeen != 1 {
					t.Fatalf("traysSeen = %d, want 1", h.traysSeen)
				}
			})
		}
	})

	t.Run("wired_collaborators_delegate", func(t *testing.T) {
		start := time.Date(2026, 11, 9, 7, 30, 0, 0, time.UTC)
		var turns donealert.Book
		turns.Working("mac/s-1", start)
		var forgot atomic.Int32
		var attns atomic.Int32
		hub := &stubHub{}
		devs := stubDevices{
			usage: assistantwire.UsageSummary{
				TPM: 12345, Tokens: 987, Requests: 42,
				Machines: []assistantwire.MachineUsage{
					{ID: "mac", Load: 1.46},
					{ID: "unnamed", Load: 0.5},
				},
			},
			summaries: map[string]devices.Summary{
				"mac": {ID: "mac", Name: "Studio Mac"},
			},
			attns: &attns,
		}
		prefs := stubDisplayPrefs(true)
		h := &fakeHost{
			FakeBase: platformtest.NewBase(t),
			sessions: []proto.Session{
				{MachineID: "mac", SessionID: "s-1", State: proto.StateWorking, UpdatedAt: start},
				{MachineID: "mac", SessionID: "s-intro", State: proto.StateUnread, SourceKind: proto.SourceRuntime, UpdatedAt: start},
			},
		}
		c := New(h, WithCollaborators(
			func() ports.Devices { return devs },
			func() ports.Hub { return hub },
			func() DisplayPrefs { return prefs },
			func() { forgot.Add(1) },
			func() opt.Option[assistantwire.TodoCounts] { return opt.Some(assistantwire.TodoCounts{NeedsYou: 3}) },
			&turns,
		))

		if !c.hideAgentIntroducedUnread(context.Background()) {
			t.Fatal("hideAgentIntroducedUnread = false with wired displayPrefs, want true")
		}

		st := c.fleetStats()
		if st.TPM != 12000 || st.Tokens != 990 || st.Requests != 42 || len(st.Loads) != 2 {
			t.Fatalf("fleetStats = %+v", st)
		}
		if st.Loads[0].Name != "Studio Mac" || st.Loads[0].Percent != 150 || st.Loads[1].Name != "unnamed" {
			t.Fatalf("fleetStats loads = %+v", st.Loads)
		}

		agents, _, _ := c.fleetInputs()
		if len(agents) != 2 || !agents[0].TurnStart.Equal(start) {
			t.Fatalf("fleetInputs TurnStart = %+v, want 2 agents with first TurnStart=%v", agents, start)
		}

		c.LiveChanged(true)
		if got := forgot.Load(); got != 1 {
			t.Fatalf("forgetCountsTold calls = %d, want 1", got)
		}

		synctest.Test(t, func(t *testing.T) {
			loopComp := New(h, WithCollaborators(
				func() ports.Devices { return devs },
				func() ports.Hub { return hub },
				func() DisplayPrefs { return prefs },
				func() { forgot.Add(1) },
				func() opt.Option[assistantwire.TodoCounts] { return opt.Some(assistantwire.TodoCounts{NeedsYou: 3}) },
				&turns,
			))
			stop := runLoop(loopComp)
			loopComp.LiveChanged(true)
			advance(200 * time.Millisecond)
			stop()
		})
		if got := forgot.Load(); got != 2 {
			t.Fatalf("forgetCountsTold calls = %d, want 2", got)
		}
		if hub.tells.Load() != 1 || attns.Load() != 1 {
			t.Fatalf("hub tells=%d attns=%d, want 1 and 1", hub.tells.Load(), attns.Load())
		}
		if len(h.countsSeen) != 1 || h.countsSeen[0].Counts.TodosNeedsYou == nil || h.countsSeen[0].Counts.TodosNeedsYou.N != 3 {
			t.Fatalf("countsSeen = %+v, want TodosNeedsYou.N=3", h.countsSeen)
		}
	})
}
