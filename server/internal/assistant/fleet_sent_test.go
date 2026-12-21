//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// toldLists are the fleet.sessions values the hub was told, in order.
func toldLists(h *lineHub) []rpc.Marshaled {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []rpc.Marshaled
	for i, e := range h.events {
		if e == assistantwire.EventFleetSessions {
			out = append(out, h.values[i].(rpc.Marshaled))
		}
	}
	return out
}

// A hub reconnect tells every machine's list, even unchanged, and each once.
func TestFleetUpTellsEveryListAgain(t *testing.T) {
	s, _, h, ids, _ := sentFleet(t, 20, 10)
	for _, stage := range []string{"initial", "unchanged"} {
		for _, id := range ids {
			s.publishSessions(id)
		}
		if n := h.toldOf(assistantwire.EventFleetSessions); n != len(ids) {
			t.Fatalf("%s lists: told %d in total, want %d", stage, n, len(ids))
		}
	}
	s.FleetUp(context.Background())
	got := toldLists(h)
	if len(got) != 2*len(ids) {
		t.Fatalf("after a reconnect told %d lists, want %d", len(got), 2*len(ids))
	}
	for i, id := range ids {
		if !bytes.Equal(got[len(ids)+i], got[i]) {
			t.Fatalf("%s told again as\n%s\nnot\n%s", id, got[len(ids)+i], got[i])
		}
	}
}

func TestFleetSessionsPatchTold(t *testing.T) {
	s, d, h, _, lists := sentFleet(t, 2, 300)
	h.Hub.(*fakeHub).setHello(func(p *Hello) { p.SessionsPatch, p.ArchivedApart = true, true })
	const machine, other = "box00", "box01"
	whole, patch := assistantwire.EventFleetSessions, assistantwire.EventFleetSessionsPatch
	count := func() int { return h.toldOf(whole) + h.toldOf(patch) }
	last := func(want string, total int) rpc.Marshaled {
		t.Helper()
		h.mu.Lock()
		defer h.mu.Unlock()
		var event string
		var payload rpc.Marshaled
		n := 0
		for i, e := range h.events {
			if e == whole || e == patch {
				n++
				event, payload = e, h.values[i].(rpc.Marshaled)
			}
		}
		if n != total || event != want {
			t.Fatalf("told %d list events ending with %q, want %d ending with %q", n, event, total, want)
		}
		return payload
	}
	decodePatch := func(payload rpc.Marshaled) assistantwire.FleetSessionsPatch {
		t.Helper()
		var p assistantwire.FleetSessionsPatch
		if err := json.Unmarshal(payload, &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	s.publishSessions(machine)
	last(whole, 1)
	s.publishSessions(other)
	last(whole, 2)

	update := func(id string, k int) {
		list := slices.Clone(lists[id][k])
		if k == 1 {
			list[150] = lists[id][0][150]
			list[150].Title = "a <b>changed</b> & more" // same size, different bytes
		}
		d.setSessions(id, list)
		s.publishSessions(id)
	}
	update(machine, 1)
	if p := decodePatch(last(patch, 3)); p.MachineID != machine || p.Base == nil || *p.Base != 0 || len(p.Rows) != 1 {
		t.Fatalf("first patch: %+v", p)
	}
	s.publishSessions(machine)
	if got := count(); got != 3 {
		t.Fatalf("unchanged list sent again: %d list events", got)
	}

	update(machine, 2)
	if p := decodePatch(last(patch, 4)); p.Base == nil || *p.Base != 1 || p.Order == nil {
		t.Fatalf("removal after one patch: %+v", p)
	}
	// A resync causes an immediate whole list despite identical bytes, and is scoped to the named machine.
	if !s.FleetEvent(t.Context(), assistantwire.EventFleetSessionsResync, json.RawMessage(`{"machine_id":"box00"}`)) {
		t.Fatal("resync was unhandled")
	}
	last(whole, 5)
	update(other, 1)
	last(patch, 6)
	update(machine, 1)
	if p := decodePatch(last(patch, 7)); p.Base == nil || *p.Base != 0 {
		t.Fatalf("first patch after resync: %+v", p)
	}

	// onHello runs before the new bus peer becomes writable. Simulate a publish that beats FleetUp to the peer.
	b := NewBusHub(BusOptions{})
	b.svc, b.ctx = s, t.Context()
	_, hello := b.client.OnConnecting()
	if err := hello(json.RawMessage(`{"sessions_patch":true}`)); err != nil {
		t.Fatal(err)
	}
	s.publishSessions(machine)
	last(whole, 8)
	s.fleetUpReset(t.Context(), false)
	last(whole, 9) // the other machine has yet to publish to this connection
	s.publishSessions(machine)
	if got := count(); got != 9 {
		t.Fatalf("handshake/FleetUp sent a duplicate list: %d events", got)
	}
	if err := b.event(t.Context(), busEvent{
		conn: b.conns.Load() + 1, name: assistantwire.EventFleetSessionsResync, params: json.RawMessage(`{"machine_id":"box00"}`),
	}); err != nil || count() != 9 {
		t.Fatalf("a resync from another connection affected this stream: %v, %d events", err, count())
	}
}

func TestFleetSessionsPatchFailedWriteStartsWhole(t *testing.T) {
	_, d, h, _, lists := sentFleet(t, 1, 12)
	h.Hub.(*fakeHub).setHello(func(p *Hello) { p.SessionsPatch = true })
	fail := true // the next sessions patch written fails
	s := New(Options{Hub: &hubOver{Hub: h.Hub, tell: func(event string, params any) error {
		if event == assistantwire.EventFleetSessionsPatch && fail {
			fail = false
			return errors.New("write failed")
		}
		return h.tell(event, params)
	}}, Logf: func(string, ...any) {}, Devices: d})
	s.publishSessions("box00")
	d.setSessions("box00", slices.Clone(lists["box00"][1]))
	s.publishSessions("box00")
	s.publishSessions("box00")
	if fail || h.toldOf(assistantwire.EventFleetSessions) != 2 || h.toldOf(assistantwire.EventFleetSessionsPatch) != 0 {
		t.Fatal("the same list after a failed patch write must be sent whole")
	}
}

// The hub marks live and archived rows unknown while a node is away.
// Its manager may stay connected throughout, with identical rows before
// and after. A patch against the earlier list cannot restore the hub.
func TestFleetResendsCompleteListAfterNodeReconnect(t *testing.T) {
	for _, apart := range []bool{false, true} {
		name := "together"
		if apart {
			name = "apart"
		}
		t.Run(name, func(t *testing.T) {
			s, d, h, ids, lists := sentFleet(t, 2, 6)
			h.Hub.(*fakeHub).setHello(func(p *Hello) { p.SessionsPatch = true; p.ArchivedApart = apart })
			when := new(byte)
			connect := func(machine string, at *byte, partial bool) {
				d.mu.Lock()
				defer d.mu.Unlock()
				n := d.machines[machine]
				n.generation, n.incomplete = at, partial
			}
			for _, machine := range ids {
				connect(machine, when, false)
				s.publishSessions(machine)
			}
			assertCounts := func(label string, n int) {
				t.Helper()
				if got := len(toldLists(h)); got != n {
					t.Errorf("%s: got %d full lists, want %d", label, got, n)
				}
				if got := h.toldOf(assistantwire.EventFleetSessionsPatch); got != 0 {
					t.Errorf("%s: unexpected patches %d", label, got)
				}
				if got := h.toldOf(assistantwire.EventFleetArchived); apart && got != n {
					t.Errorf("%s: got %d archive reports, want %d", label, got, n)
				}
			}
			assertCounts("initial", 2)
			machine := ids[0]
			next := new(byte)
			connect(machine, next, true)
			s.publishSessions(machine)
			assertCounts("partial reconnect", 2)
			d.setSessions(machine, slices.Clone(lists[machine][1]))
			if _, known := s.publishListAtArchiveMark(machine); known {
				t.Fatal("changed partial reconnect became a publication baseline")
			}
			assertCounts("changed partial reconnect", 2)
			d.setSessions(machine, slices.Clone(lists[machine][0]))
			connect(machine, next, false)
			s.publishSessions(machine)
			s.publishSessions(ids[1])
			s.publishSessions(machine)
			assertCounts("complete reconnect", 3)
			sent := toldLists(h)
			if len(sent) == 3 && !bytes.Equal(sent[0], sent[2]) {
				t.Fatal("did not resend the same machine's list")
			}
		})
	}
}

func TestFleetRejectsCrossConnectionSnapshot(t *testing.T) {
	_, d, h, ids, _ := sentFleet(t, 1, 4)
	machine := ids[0]
	next := new(byte)
	v := overDevs(d)
	v.sessions = func(id string) ([]proto.Session, bool) {
		rows, ok := d.Sessions(id)
		d.mu.Lock()
		d.machines[id].generation = next
		d.mu.Unlock()
		return rows, ok
	}
	s := New(Options{Hub: &hubOver{Hub: h.Hub, tell: h.tell}, Logf: func(string, ...any) {}, Devices: v})
	if _, known := s.publishListAtArchiveMark(machine); known || len(toldLists(h)) != 0 {
		t.Fatal("a read spanning two connections cannot establish the new baseline")
	}
	s.publishSessions(machine)
	if got := len(toldLists(h)); got != 1 {
		t.Fatalf("fresh snapshot was not sent once: %d", got)
	}
}

func TestFleetRetriesReconnectDelivery(t *testing.T) {
	_, d, h, ids, _ := sentFleet(t, 1, 3)
	machine := ids[0]
	h.Hub.(*fakeHub).setHello(func(p *Hello) { p.ArchivedApart = true })
	d.setSessions(machine, []proto.Session{})
	d.mu.Lock()
	d.machines[machine].generation = new(byte)
	d.mu.Unlock()
	var fail atomic.Bool
	s := New(Options{Hub: &hubOver{Hub: h.Hub, tell: func(event string, payload any) error {
		if fail.Load() && (event == assistantwire.EventFleetSessions || event == assistantwire.EventFleetArchived) {
			return errors.New("write failed")
		}
		return h.tell(event, payload)
	}}, Logf: func(string, ...any) {}, Devices: d})
	s.publishSessions(machine)
	d.mu.Lock()
	d.machines[machine].generation = new(byte)
	d.mu.Unlock()
	fail.Store(true)
	s.publishSessions(machine)
	fail.Store(false)
	d.mu.Lock()
	d.machines[machine].incomplete = true
	d.mu.Unlock()
	if _, known := s.publishListAtArchiveMark(machine); known {
		t.Fatal("failed notification allowed an incomplete retry")
	}
	d.mu.Lock()
	d.machines[machine].incomplete = false
	d.mu.Unlock()
	s.publishSessions(machine)
	s.publishSessions(machine)
	if len(toldLists(h)) != 2 || h.toldOf(assistantwire.EventFleetArchived) != 2 {
		t.Fatal("the first successful retry must resend both empty snapshots, exactly once")
	}
}

func TestFleetConnectionWithOnlyPartialRows(t *testing.T) {
	s, d, h, ids, lists := sentFleet(t, 1, 5)
	h.Hub.(*fakeHub).setHello(func(p *Hello) { p.SessionsPatch = true })
	machine := ids[0]
	publish := func(at *byte, partial bool, n int) {
		t.Helper()
		d.mu.Lock()
		device := d.machines[machine]
		device.generation, device.incomplete = at, partial
		d.mu.Unlock()
		s.publishSessions(machine)
		if got := len(toldLists(h)); got != n || h.toldOf(assistantwire.EventFleetSessionsPatch) != 0 {
			t.Fatalf("full lists %d, want %d and no cross-connection patches", got, n)
		}
	}
	first, next := new(byte), new(byte)
	publish(first, true, 1)
	d.setSessions(machine, slices.Clone(lists[machine][1]))
	publish(next, true, 1)
	publish(next, false, 2)
	publish(next, false, 2)
	publish(nil, false, 3)
	publish(nil, false, 3)
	d.setSessions(machine, []proto.Session{})
	publish(first, false, 4)
	publish(next, false, 5)
	publish(next, false, 5)
}
