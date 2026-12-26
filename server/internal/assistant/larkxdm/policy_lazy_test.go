package larkxdm

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
)

type policyCtxKey struct{}

// The owner's switch is read when a turn asks, under the turn's context, every time: a change applies to the next
// turn, a switch that cannot be read counts as off whatever it said before, and no value counts as off.
func TestSettingsPolicyReadsEachTurnAndUnreadableIsOff(t *testing.T) {
	type stored struct{ unrestricted *bool }
	on, off := true, false
	value, readable, reads := stored{unrestricted: &on}, true, 0
	var seen any
	policy := SettingsPolicy(func(ctx context.Context) (stored, bool) {
		reads++
		seen = ctx.Value(policyCtxKey{})
		return value, readable
	}, func(v stored) *bool { return v.unrestricted })
	ctx := context.WithValue(context.Background(), policyCtxKey{}, "turn")
	for i, step := range []struct {
		value    *bool
		readable bool
		want     bool
	}{
		{&on, true, true},
		{&off, true, false},
		{&on, true, true},
		{&on, false, false},
		{nil, true, false},
	} {
		value, readable = stored{unrestricted: step.value}, step.readable
		if got := policy(ctx); got != step.want {
			t.Fatalf("step %d: policy = %v, want %v", i, got, step.want)
		}
		if reads != i+1 || seen != "turn" {
			t.Fatalf("step %d: reads %d, context value %v: the switch must be read on each turn under its context", i, reads, seen)
		}
	}
}

// Reading the owner's switch may wait on the settings store. A visitor's turn waiting there must not hold the book's
// lock: another visitor's turn goes ahead meanwhile.
func TestUnrestrictedPolicyReadHoldsNoBookLock(t *testing.T) {
	ctx := context.Background()
	s, h, _ := newTestService("auto")
	delete(s.book.records, "u_guest/oc_dm")
	entered, release := make(chan struct{}), make(chan struct{})
	s.SetUnrestrictedPolicy(func(context.Context) bool {
		close(entered)
		<-release
		return false
	})
	full := basePhase1Turn()
	full.RequestID, full.SenderID, full.ChatID, full.FullSession = "om_full", "u_full", "oc_full", true
	fullDone := make(chan error, 1)
	go func() { fullDone <- s.Start(ctx, full) }()
	select {
	case <-entered:
	case err := <-fullDone:
		t.Fatalf("the full-session turn did not read the switch: %v", err)
	}

	narrow := basePhase1Turn()
	narrow.RequestID, narrow.SenderID, narrow.ChatID = "om_narrow", "u_narrow", "oc_narrow"
	narrowDone := make(chan error, 1)
	go func() { narrowDone <- s.Start(ctx, narrow) }()
	select {
	case err := <-narrowDone:
		if err != nil {
			t.Fatalf("narrow turn: %v", err)
		}
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("another visitor's turn waited for the switch read: it holds the book's lock")
	}
	close(release)
	if err := <-fullDone; err != nil {
		t.Fatalf("full-session turn: %v", err)
	}
	if len(h.startReqs) != 2 {
		t.Fatalf("starts = %d, want both turns", len(h.startReqs))
	}
}

// The root wiring installs the policy on every call that reaches the component while turns read it (#41500 made that
// safe); under -race, concurrent installs and reads stay free of data races.
func TestUnrestrictedPolicyInstallAndReadConcurrently(t *testing.T) {
	s := &Service{}
	var wg sync.WaitGroup
	for i := range 8 {
		on := i%2 == 0
		wg.Go(func() {
			for range 100 {
				s.SetUnrestrictedPolicy(func(context.Context) bool { return on })
				_ = s.unrestrictedEnabled(context.Background())
			}
		})
	}
	wg.Wait()
}

// slowMachineHost counts its MachineID calls; with release set, its first call waits until released, as a cold
// settings read would.
type slowMachineHost struct {
	*testHost
	calls            atomic.Int32
	entered, release chan struct{}
}

func (h *slowMachineHost) MachineID(ctx context.Context) string {
	if h.calls.Add(1) == 1 && h.release != nil {
		close(h.entered)
		<-h.release
	}
	return h.testHost.MachineID(ctx)
}

// This computer's name may wait on the settings store too. A visitor's turn waiting there must not hold the book's
// lock: another visitor's turn goes ahead meanwhile.
func TestMachineIDReadHoldsNoBookLock(t *testing.T) {
	ctx := context.Background()
	h := &slowMachineHost{testHost: &testHost{store: &testStore{}}, entered: make(chan struct{}), release: make(chan struct{})}
	s := &Service{newID: h.allocSessionID}
	s.Bind(h)
	b := s.larkxDMBook()
	b.records, b.loaded = map[string]*record{}, true
	first := basePhase1Turn()
	first.RequestID, first.SenderID, first.ChatID = "om_first", "u_first", "oc_first"
	firstDone := make(chan error, 1)
	go func() { firstDone <- s.Start(ctx, first) }()
	select {
	case <-h.entered:
	case err := <-firstDone:
		t.Fatalf("the turn did not read the computer's name: %v", err)
	}

	second := basePhase1Turn()
	second.RequestID, second.SenderID, second.ChatID = "om_second", "u_second", "oc_second"
	secondDone := make(chan error, 1)
	go func() { secondDone <- s.Start(ctx, second) }()
	select {
	case err := <-secondDone:
		if err != nil {
			t.Fatalf("second turn: %v", err)
		}
	case <-time.After(5 * time.Second):
		close(h.release)
		t.Fatal("another visitor's turn waited for the computer's name: the read holds the book's lock")
	}
	close(h.release)
	if err := <-firstDone; err != nil {
		t.Fatalf("first turn: %v", err)
	}
	if len(h.startReqs) != 2 {
		t.Fatalf("starts = %d, want both turns", len(h.startReqs))
	}
}

// flipAfterFirstRead installs a switch that says first on its first read and the opposite on every later one, and
// returns how many times it was read.
func flipAfterFirstRead(s *Service, first bool) *int {
	reads := new(int)
	s.SetUnrestrictedPolicy(func(context.Context) bool {
		*reads++
		return first != (*reads > 1)
	})
	return reads
}

// A turn reads the owner's switch once: the session it starts and the record it keeps carry that one decision,
// whatever a later read would say.
func TestATurnStartsWithTheDecisionItsRecordKeeps(t *testing.T) {
	for _, first := range []bool{true, false} {
		s, h, _ := newTestService("auto")
		delete(s.book.records, "u_guest/oc_dm")
		reads := flipAfterFirstRead(s, first)
		turn := basePhase1Turn()
		turn.RequestID, turn.FullSession = "om_full", true
		if err := s.Start(t.Context(), turn); err != nil {
			t.Fatal(err)
		}
		rec := s.book.records[key(string(turn.SenderID), string(turn.ChatID))]
		if *reads != 1 || len(h.startReqs) != 1 || rec == nil {
			t.Fatalf("first=%v: %d reads, %d starts, record %+v; want one read, one start, a record", first, *reads, len(h.startReqs), rec)
		}
		if req := h.startReqs[0]; !req.fullSession || req.unrestricted != first || rec.Unrestricted != first {
			t.Fatalf("first=%v: started %+v, record unrestricted=%v; both want %v", first, req, rec.Unrestricted, first)
		}
	}
}

// The fresh session that replaces a full session from before visitor isolation is part of the same turn: it starts
// with the turn's decision, not a second read of the switch.
func TestARotatedStartKeepsTheTurnsDecision(t *testing.T) {
	ctx := t.Context()
	s, h, _ := newTestService("auto")
	delete(s.book.records, "u_guest/oc_dm")
	ids := []string{"sess_old", "sess_fresh"}
	h.nextSessionID = func() string { id := ids[0]; ids = ids[min(1, len(ids)-1):]; return id }
	turn1 := basePhase1Turn()
	turn1.RequestID, turn1.FullSession = "om_turn1", true
	if err := s.Start(ctx, turn1); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]string{"request_id": "om_turn1", "text": "Done."})
	if res := s.ReplyCallBySession(ctx, "sess_old", ReplyTool, args); res.IsError {
		t.Fatalf("turn1 reply: %+v", res)
	}

	reads := flipAfterFirstRead(s, false)
	h.sendErr = &rpc.Error{Code: "visitor_session_mismatch", Message: "predates visitor isolation"}
	turn2 := turn1
	turn2.RequestID = "om_turn2"
	if err := s.Start(ctx, turn2); err != nil {
		t.Fatal(err)
	}
	rec := s.book.records[key(string(turn2.SenderID), string(turn2.ChatID))]
	if *reads != 1 || len(h.startReqs) != 2 || rec == nil || rec.SessionID != "sess_fresh" {
		t.Fatalf("%d reads, %d starts, record %+v; want one read and a rotation to sess_fresh", *reads, len(h.startReqs), rec)
	}
	if req := h.startReqs[1]; req.sessionID != "sess_fresh" || !req.fullSession || req.unrestricted || rec.Unrestricted {
		t.Fatalf("rotated start %+v, record unrestricted=%v; want the turn's decision, restricted", req, rec.Unrestricted)
	}
}

// A repeated hand-over of a request that already started reads neither the owner's switch nor this computer's name:
// a cold or stalled settings read never delays it.
func TestARepeatedHandOverReadsNoSettings(t *testing.T) {
	for _, full := range []bool{false, true} {
		h := &slowMachineHost{testHost: &testHost{store: &testStore{}}}
		s := &Service{newID: h.allocSessionID}
		s.Bind(h)
		reads := 0
		s.SetUnrestrictedPolicy(func(context.Context) bool { reads++; return false })
		b := s.larkxDMBook()
		b.records, b.loaded = map[string]*record{}, true
		turn := basePhase1Turn()
		turn.RequestID, turn.FullSession = "om_once", full
		if err := s.Start(t.Context(), turn); err != nil {
			t.Fatal(err)
		}
		machineReads, switchReads := h.calls.Load(), reads
		if err := s.Start(t.Context(), turn); err != nil {
			t.Fatalf("full=%v: repeated hand-over: %v", full, err)
		}
		if h.calls.Load() != machineReads || reads != switchReads || len(h.startReqs) != 1 {
			t.Fatalf("full=%v: the repeat read the computer's name %d more times and the switch %d more times, starts %d; want none and one start",
				full, h.calls.Load()-machineReads, reads-switchReads, len(h.startReqs))
		}
	}
}

// A second hand-over of a request whose first hand-over is under way (here: reading this computer's name) waits for
// it: it neither starts the request beside it nor gives up, and once the first one has started it, it finds the
// request started and delivers nothing.
func TestASecondHandOverWaitsForTheOneUnderWay(t *testing.T) {
	h := newGatedHost(nil)
	h.machineIn, h.machineGate = make(chan struct{}), make(chan struct{})
	s := gatedService(h)
	first := handOver(s, 1, "om_a")
	<-h.machineIn
	second := handOver(s, 2, "om_a")
	select {
	case err := <-second:
		t.Fatalf("the second hand-over ended (%v) while the first was under way", err)
	case d := <-h.deliveries:
		t.Fatalf("hand-over %d delivered while the first was still reading", d.handover)
	case <-time.After(200 * time.Millisecond):
	}
	close(h.machineGate)
	d := <-h.deliveries
	if d.handover != 1 {
		t.Fatalf("hand-over %d delivered first, want the first one", d.handover)
	}
	d.answer <- nil
	if err := <-first; err != nil {
		t.Fatalf("first: %v", err)
	}
	select {
	case err := <-second:
		if err != nil {
			t.Fatalf("second: %v", err)
		}
	case d := <-h.deliveries:
		t.Fatalf("hand-over %d delivered the started request again", d.handover)
	case <-time.After(5 * time.Second):
		t.Fatal("the second hand-over did not end after the first one")
	}
}

// When the first hand-over's start fails, the second hand-over that waited for it starts the request itself.
func TestASecondHandOverRetriesAFailedStart(t *testing.T) {
	h := newGatedHost(nil)
	s := gatedService(h)
	first := handOver(s, 1, "om_a")
	d := <-h.deliveries
	second := handOver(s, 2, "om_a")
	select {
	case err := <-second:
		t.Fatalf("the second hand-over ended (%v) while the first one's start was under way", err)
	case d2 := <-h.deliveries:
		t.Fatalf("hand-over %d delivered beside the first one's start", d2.handover)
	case <-time.After(200 * time.Millisecond): // it waits
	}
	d.answer <- errors.New("start failed")
	if err := <-first; err == nil {
		t.Fatal("the failed start ended without an error")
	}
	select {
	case d = <-h.deliveries:
	case err := <-second:
		t.Fatalf("the second hand-over ended (%v) without retrying the failed start", err)
	case <-time.After(5 * time.Second):
		t.Fatal("the second hand-over did not retry")
	}
	if d.handover != 2 {
		t.Fatalf("hand-over %d retried, want the second one", d.handover)
	}
	d.answer <- nil
	if err := <-second; err != nil {
		t.Fatalf("second: %v", err)
	}
}

// When the first hand-over fails before it starts anything (its record cannot be saved), the second hand-over that
// waited for it starts the request itself rather than taking the failed one for a start under way.
func TestASecondHandOverRetriesAfterAFailureBeforeTheStart(t *testing.T) {
	st := &onceFailStore{testStore: &testStore{}}
	h := newGatedHost(st)
	h.machineIn, h.machineGate = make(chan struct{}), make(chan struct{})
	s := gatedService(h)
	first := handOver(s, 1, "om_a")
	<-h.machineIn
	second := handOver(s, 2, "om_a")
	select {
	case err := <-second:
		t.Fatalf("the second hand-over ended (%v) while the first was under way", err)
	case d := <-h.deliveries:
		t.Fatalf("hand-over %d delivered while the first was still reading", d.handover)
	case <-time.After(200 * time.Millisecond): // it waits
	}
	st.failNext.Store(true)
	close(h.machineGate)
	if err := <-first; err == nil {
		t.Fatal("a hand-over whose record could not be saved ended without an error")
	}
	select {
	case d := <-h.deliveries:
		if d.handover != 2 {
			t.Fatalf("hand-over %d delivered, want the second one", d.handover)
		}
		d.answer <- nil
	case err := <-second:
		t.Fatalf("the second hand-over ended (%v) without starting the request", err)
	case <-time.After(5 * time.Second):
		t.Fatal("the second hand-over did not start the request")
	}
	if err := <-second; err != nil {
		t.Fatalf("second: %v", err)
	}
}
