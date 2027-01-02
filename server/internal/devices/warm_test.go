package devices

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A node that drops and comes straight back (a resident node restarting on a new binary) is not news: the machine
// shows online meanwhile and nothing goes to the apps; one that stays away shows offline once the grace is over.
func TestNodeReconnectGrace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newTestDevices(t)
		m := newMachine(h, MachineConfig{ID: "box", Name: "box"})
		m.reconnectGrace = 150 * time.Millisecond // this machine's own: no package var for another test's run to read
		h.addEntry(m)
		go h.reportLoop(h.ctx)
		m.online = true
		m.sessions = []proto.Session{{SessionID: "s1", Status: proto.StatusWorking}}
		h.report(false)
		seen := 0
		// machinesSent is how many reports since the last look said the machine is offline, and whether the last is online.
		machinesSent := func() (n int, online bool) {
			f := h.host()
			f.mu.Lock()
			defer f.mu.Unlock()
			online = true
			for _, st := range f.states[seen:] {
				if len(st.Machines) == 1 {
					online = st.Machines[0].Machine.Online
					if !online {
						n++
					}
				}
			}
			seen = len(f.states)
			return n, online
		}

		machinesSent()
		m.detach(errors.New("node exited"), false)
		if !m.snapshot().Online || m.sessionList()[0].Status != proto.StatusWorking {
			t.Fatal("a node that just disconnected shows offline at once")
		}
		time.Sleep(100 * time.Millisecond)
		synctest.Wait()
		if n, _ := machinesSent(); n != 0 {
			t.Fatalf("the apps were told about a disconnect within the grace (%d)", n)
		}
		time.Sleep(3 * m.reconnectGrace)
		if m.snapshot().Online || m.sessionList()[0].Status != proto.StatusUnknown {
			t.Fatal("still online after the grace")
		}
		if n, online := machinesSent(); n != 1 || online {
			t.Fatalf("offline after the grace: %d broadcasts, online %v", n, online)
		}
	})
}

// Shown says whether a machine's list is its node's, and until when it is shown as before while its node is away
// (the assistant's direction sessions read it, #11458): no list yet on a connection is not an empty list, and the
// reconnect grace says when it ends.
func TestShownListedAndUntil(t *testing.T) {
	h := newTestDevices(t)
	m := newMachine(h, MachineConfig{ID: "box", Name: "box"})
	m.reconnectGrace = time.Hour // this machine's own; the test ends long before it
	h.addEntry(m)
	m.mu.Lock()
	m.online = true
	m.mu.Unlock()
	if s, ok := h.Shown("box"); !ok || s.Listed || !s.Until.IsZero() {
		t.Fatalf("connected with no list yet: %+v, %v", s, ok)
	}
	m.mu.Lock()
	m.sessions, m.sessionsListed = []proto.Session{}, true
	m.mu.Unlock()
	if s, _ := h.Shown("box"); !s.Listed || !s.Until.IsZero() {
		t.Fatalf("an empty list given: %+v", s)
	}
	m.detach(errors.New("connection timed out"), false)
	if s, _ := h.Shown("box"); !s.Listed || !s.Until.After(time.Now()) || !m.snapshot().Online || h.summaryOf(m).StatusTimedOut {
		t.Fatalf("within the reconnect grace: %+v", s)
	}
	if _, ok := h.Shown("nobody"); ok {
		t.Fatal("a machine there is none of")
	}
}

func TestDefaultReconnectGraceByKind(t *testing.T) {
	h := newTestDevices(t)
	cases := []struct {
		kind string
		want time.Duration
	}{
		{kind: "", want: reconnectGrace},
		{kind: "local", want: reconnectGrace},
		{kind: "ssh", want: reconnectGrace},
		{kind: "tailcat", want: reconnectGrace},
		{kind: kindLink, want: reconnectGrace},
		{kind: kindService, want: serviceReconnectGrace},
	}
	for _, tc := range cases {
		if got := defaultReconnectGrace(tc.kind); got != tc.want {
			t.Errorf("defaultReconnectGrace(%q) = %v, want %v", tc.kind, got, tc.want)
		}
		m := newMachine(h, MachineConfig{ID: "box-" + tc.kind, Name: "box", Kind: tc.kind})
		if m.reconnectGrace != tc.want {
			t.Errorf("newMachine(Kind=%q).reconnectGrace = %v, want %v", tc.kind, m.reconnectGrace, tc.want)
		}
	}
}

// Remote kind: service machines get serviceReconnectGrace (12 s) so a 5-7 s hot-restart across a higher-RTT link does
// not flap offline after the 5 s local default, while still marking offline once the full service grace elapses.
func TestServiceReconnectGraceSurvivesPastLocalDefault(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newTestDevices(t)
		m := newMachine(h, MachineConfig{ID: "svc-box", Name: "svc-box", Kind: kindService, Address: "127.0.0.1:9443"})
		h.addEntry(m)
		go h.reportLoop(h.ctx)
		m.mu.Lock()
		m.online = true
		m.sessions = []proto.Session{{SessionID: "s1", Status: proto.StatusWorking}}
		m.mu.Unlock()
		h.report(false)
		synctest.Wait()

		seen := 0
		offlineBroadcasts := func() (n int, online bool) {
			f := h.host()
			f.mu.Lock()
			defer f.mu.Unlock()
			online = true
			for _, st := range f.states[seen:] {
				if len(st.Machines) == 1 {
					online = st.Machines[0].Machine.Online
					if !online {
						n++
					}
				}
			}
			seen = len(f.states)
			return n, online
		}
		offlineBroadcasts()

		m.detach(errors.New("connector stream closed"), false)
		if !m.snapshot().Online || m.sessionList()[0].Status != proto.StatusWorking {
			t.Fatal("service machine went offline immediately after detach")
		}

		// Past the 5 s non-service default (e.g. 7 s jitter during a remote hot-update), the service machine stays warm.
		time.Sleep(reconnectGrace + 2*time.Second) // sleep-ok: advances synctest virtual clock without wall-clock wait
		synctest.Wait()
		if !m.snapshot().Online || m.sessionList()[0].Status != proto.StatusWorking {
			t.Fatal("service machine went offline before serviceReconnectGrace elapsed")
		}
		if n, _ := offlineBroadcasts(); n != 0 {
			t.Fatalf("apps received %d offline broadcast(s) while service machine was still within grace", n)
		}

		// Once the full serviceReconnectGrace expires, the machine reports offline and sessions flip to StatusUnknown.
		time.Sleep(serviceReconnectGrace - reconnectGrace) // sleep-ok: advances synctest virtual clock without wall-clock wait
		synctest.Wait()
		if m.snapshot().Online || m.sessionList()[0].Status != proto.StatusUnknown {
			t.Fatal("service machine stayed online after serviceReconnectGrace elapsed")
		}
		if n, online := offlineBroadcasts(); n != 1 || online {
			t.Fatalf("after service grace: %d offline broadcasts, online %v", n, online)
		}
	})
}

// Persona Link machines keep their immediate-offline detach behavior even though their Machine.reconnectGrace is non-zero.
func TestLinkMachineDetachStaysImmediateOffline(t *testing.T) {
	h := newTestDevices(t)
	m := newMachine(h, MachineConfig{ID: "link-box", Name: "link-box", Kind: kindLink})
	h.addEntry(m)
	m.mu.Lock()
	m.online = true
	m.sessions = []proto.Session{{SessionID: "s1", Status: proto.StatusWorking}}
	m.mu.Unlock()

	m.detach(errors.New("link closed"), false)
	if m.snapshot().Online || m.sessionList()[0].Status != proto.StatusUnknown {
		t.Fatalf("kindLink machine should go offline immediately on detach: online=%v status=%v", m.snapshot().Online, m.sessionList()[0].Status)
	}
}
