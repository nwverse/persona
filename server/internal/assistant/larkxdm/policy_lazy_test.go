package larkxdm

import (
	"context"
	"sync"
	"testing"
	"time"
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
				_ = s.UnrestrictedEnabled(context.Background())
			}
		})
	}
	wg.Wait()
}
