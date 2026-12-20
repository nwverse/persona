package node

import (
	"context"
	"testing"
	"time"
)

func TestSwitchAdmissionOnlyHoldsAfterFreshUncontestedProof(t *testing.T) {
	a := new(switchAdmission)
	idle := func(context.Context) bool { return true }
	enter := func() func() {
		done, err := a.enter()
		if err != nil {
			t.Fatal(err)
		}
		return done
	}
	finish := enter()
	if a.inspect(t.Context(), idle) != "" {
		t.Fatal("proof issued for admitted work")
	}
	finish()
	if p := a.inspect(t.Context(), func(context.Context) bool { enter()(); return true }); p != "" {
		t.Fatal("work submitted and completed during a scan did not invalidate it")
	}
	p := a.inspect(t.Context(), idle)
	enter()()
	if p == "" || a.confirm(t.Context(), p, idle) {
		t.Fatal("activity after inspection allowed a switch")
	}
	ctx, cancel := context.WithCancel(t.Context())
	if p := a.inspect(ctx, func(context.Context) bool { cancel(); return true }); p != "" {
		t.Fatal("cancelled inspection produced proof")
	}
	p = a.inspect(t.Context(), idle)
	a.validUntil = time.Now().Add(-time.Second)
	if a.confirm(t.Context(), p, idle) {
		t.Fatal("stale proof accepted")
	}
	p = a.inspect(t.Context(), idle)
	if a.confirm(t.Context(), "", idle) || a.confirm(t.Context(), "wrong", idle) || !a.confirm(t.Context(), p, idle) || a.confirm(t.Context(), p, idle) {
		t.Fatal("proof not single use")
	}
	if _, err := a.enter(); err == nil {
		t.Fatal("accepted a new turn during release")
	}
	a.heldUntil = time.Now().Add(-time.Second)
	enter()()
}

func TestSwitchRejectsMissingAuthorityAndUnlistedRuntime(t *testing.T) {
	n := new(Node)
	if n.verifySwitchIdle(t.Context()) {
		t.Fatal("missing sources declared idle")
	}
	b := &runtimeRegistry{conns: map[int]*runtimeConn{1: {ready: true}}}
	if b.switchQuiet() {
		t.Fatal("unlisted runtime declared idle")
	}
	b.conns = nil
	turn := &agyCompanionTurn{inFlight: 1}
	b.agyWork = map[string]*agyCompanionTurn{"conversation": turn}
	if b.switchQuiet() {
		t.Fatal("unlisted AGY turn did not block")
	}
	turn.inFlight = 0
	turn.active = true
	if b.switchQuiet() {
		t.Fatal("settling AGY turn did not block")
	}
	turn.active = false
	if !b.switchQuiet() {
		t.Fatal("settled turn still blocking")
	}
}

func TestSwitchRejectsOverlappingScans(t *testing.T) {
	var a switchAdmission
	ok := func(context.Context) bool { return true }
	if p := a.inspect(t.Context(), func(ctx context.Context) bool {
		if a.inspect(ctx, ok) != "" {
			t.Fatal("overlapping probe succeeded")
		}
		return false
	}); p != "" {
		t.Fatal("partial inspection issued proof")
	}
}

func TestNativeActivityRecheckedBehindAdmission(t *testing.T) {
	var a switchAdmission
	quiet := func(context.Context) bool { return true }
	proof := a.inspect(t.Context(), quiet)
	checked := false
	if a.confirm(t.Context(), proof, func(context.Context) bool {
		checked = true
		if _, err := a.enter(); err == nil {
			t.Fatal("new send admitted during final native read")
		}
		// An independently started CLI task appeared since the first probe.
		return false
	}) || !checked {
		t.Fatal("native state changed before release")
	}
	done, err := a.enter()
	if err != nil {
		t.Fatalf("a failed verification held admission: %v", err)
	}
	done()
	if a.confirm(t.Context(), proof, quiet) {
		t.Fatal("reused a failed proof")
	}
}
