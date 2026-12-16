//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// The switch must be reachable through persona_settings/allOwnSettings and
// read back as the stored effective value (#33479).
func TestRelayNoInterruptOwnerTurnBoundToOwnSettings(t *testing.T) {
	ctx := context.Background()
	s, _ := newQuietService(t)
	const key = "assistant.relay_no_interrupt_owner_turn"
	var entry *ownSetting
	for i := range s.allOwnSettings() {
		if s.allOwnSettings()[i].Key == key {
			entry = &s.allOwnSettings()[i]
			break
		}
	}
	if entry == nil {
		t.Fatalf("%s is not bound into allOwnSettings()", key)
	}
	if v, err := entry.get(ctx); err != nil || v != "false" {
		t.Fatalf("default get = %q, %v; want false", v, err)
	}
	// The set path needs a persisted store; the quiet service has none, so flip
	// the stored setting the same way updateSettings would and read through the
	// registered getter to prove the binding resolves the effective value.
	setSettings(t, s, func(v *Settings) {
		on := true
		v.RelayNoInterruptOwnerTurn = &on
	})
	if v, err := entry.get(ctx); err != nil || v != "true" {
		t.Fatalf("after enable get = %q, %v; want true", v, err)
	}
	if !s.relayNoInterruptOwnerTurn(ctx) {
		t.Fatal("service effective value must be on after enable")
	}
}

func TestOwnerTurnPreemptAllowedGate(t *testing.T) {
	ctx := context.Background()

	t.Run("default off keeps authorization semantics", func(t *testing.T) {
		s, _ := newQuietService(t)
		ownerTurnTimes(t, time.Hour, time.Hour)
		s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "conv1"})
		// No owner authorization: still blocked by the existing gate.
		if s.ownerTurnPreemptAllowed(ctx, "conv1", false) {
			t.Fatal("unauthorized relay must not preempt an active owner turn")
		}
		// An owner quote authorizes preemption exactly as before.
		if !s.ownerTurnPreemptAllowed(ctx, "conv1", true) {
			t.Fatal("owner-authorized relay must still preempt with the switch off")
		}
	})

	t.Run("switch on blocks every relay authorization", func(t *testing.T) {
		s, _ := newQuietService(t)
		setSettings(t, s, func(v *Settings) {
			on := true
			v.RelayNoInterruptOwnerTurn = &on
		})
		ownerTurnTimes(t, time.Hour, time.Hour)
		s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "conv1"})
		if s.ownerTurnPreemptAllowed(ctx, "conv1", true) {
			t.Fatal("the guard must block even owner-quoted relay preemption while the owner turn is active")
		}
		if s.relayNoInterruptOwnerTurn(ctx) != true {
			t.Fatal("effective setting should read true")
		}
	})

	t.Run("inactive turn is always preemptible", func(t *testing.T) {
		s, _ := newQuietService(t)
		setSettings(t, s, func(v *Settings) {
			on := true
			v.RelayNoInterruptOwnerTurn = &on
		})
		if !s.ownerTurnPreemptAllowed(ctx, "conv-empty", false) {
			t.Fatal("no active owner turn: preemption must be allowed")
		}
	})
}

func TestSuppressRelayInterjectForOwnerTurn(t *testing.T) {
	ctx := context.Background()

	t.Run("strips machine relay interject while owner turn active", func(t *testing.T) {
		s, _ := newQuietService(t)
		setSettings(t, s, func(v *Settings) {
			on := true
			v.RelayNoInterruptOwnerTurn = &on
		})
		ownerTurnTimes(t, time.Hour, time.Hour)
		s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "conv1"})
		msg := relayMsg{Tool: superviseTool, Interject: true}
		s.suppressRelayInterjectForOwnerTurn(ctx, "conv1", &msg)
		if msg.Interject {
			t.Fatal("machine relay interject must be suppressed behind the owner turn")
		}
	})

	t.Run("keeps owner card answer interject", func(t *testing.T) {
		s, _ := newQuietService(t)
		setSettings(t, s, func(v *Settings) {
			on := true
			v.RelayNoInterruptOwnerTurn = &on
		})
		ownerTurnTimes(t, time.Hour, time.Hour)
		s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "conv1"})
		msg := relayMsg{Tool: askAnswerTool, Interject: true, Owner: true}
		s.suppressRelayInterjectForOwnerTurn(ctx, "conv1", &msg)
		if !msg.Interject {
			t.Fatal("an owner card answer must keep its interject intent")
		}
	})

	t.Run("off leaves interject untouched", func(t *testing.T) {
		s, _ := newQuietService(t)
		ownerTurnTimes(t, time.Hour, time.Hour)
		s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "conv1"})
		msg := relayMsg{Tool: superviseTool, Interject: true}
		s.suppressRelayInterjectForOwnerTurn(ctx, "conv1", &msg)
		if !msg.Interject {
			t.Fatal("with the switch off the legacy interject must remain")
		}
	})
}

// Through the real conversation_send path: an urgent interrupt relay arriving
// while the owner's own turn is active is queued, not interjected, once the
// guard switch is on (#33479). The off-state authorization matrix is covered by
// TestOwnerTurnPreemptAllowedGate and the existing receipt tests.
func TestConversationSendRelayQueuedDuringOwnerTurnWhenGuardOn(t *testing.T) {
	s, f := newQuietService(t)
	stopHolds(t, s)
	ctx := t.Context()
	setSettings(t, s, func(v *Settings) {
		v.UrgentRelay = true
		on := true
		v.RelayNoInterruptOwnerTurn = &on
	})
	f.setLocale("en")
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusWorking})
	f.mu.Lock()
	f.known["conv2"] = true
	f.mu.Unlock()
	ownerTurnTimes(t, time.Hour, time.Hour)
	s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "conv2"})

	args := json.RawMessage(`{"id":"conv2","text":"urgent relay","priority":"urgent","interrupt":true}`)
	out, err := s.toolConversationSend(ctx, "conv1", args)
	if err != nil {
		t.Fatal(err)
	}
	if sent := f.sentTo("conv2"); sent != 0 {
		t.Fatalf("guard on: relay interrupted/sent directly %d times; output=%q", sent, out)
	}
	if q := s.queuedFor("conv2"); q != 1 {
		t.Fatalf("guard on: queued=%d, want 1; output=%q", q, out)
	}
	if !strings.Contains(out, "queued") {
		t.Fatalf("guard on: want a queued receipt, got %q", out)
	}
}
