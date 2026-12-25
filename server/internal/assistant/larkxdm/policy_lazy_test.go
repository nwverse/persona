package larkxdm

import (
	"context"
	"encoding/json"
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

// slowMachineHost waits in its first MachineID call until released, as a cold settings read would.
type slowMachineHost struct {
	*testHost
	calls            atomic.Int32
	entered, release chan struct{}
}

func (h *slowMachineHost) MachineID(ctx context.Context) string {
	if h.calls.Add(1) == 1 {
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
