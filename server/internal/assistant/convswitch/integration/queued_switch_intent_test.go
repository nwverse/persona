package integration_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/undelivered"
	"github.com/nwverse/persona/server/internal/proto"
)

// ask is the hub asking what the app's message runs on, the first the manager hears of it. Nothing is sent yet.
func (r *queuedSwitchRig) ask(session, id string) error {
	_, err := r.s.SendParams(r.t.Context(), assistant.SendParams{MachineID: "server", SessionID: session, Human: true,
		Params: map[string]any{"text": id + " words", "client_msg_id": id}})
	return err
}

func (r *queuedSwitchRig) hear(session, id string) {
	r.t.Helper()
	if err := r.ask(session, id); err != nil {
		r.t.Fatalf("the parameters of %s: %v", id, err)
	}
}

// failSwitch has the waiting switch fail, and its notice put away.
func (r *queuedSwitchRig) failSwitch(operation string) {
	r.t.Helper()
	r.refusePreparations(true)
	r.setTurn(proto.StatusIdle)
	r.untilFailed(operation)
	r.refusePreparations(false)
	r.putAway(operation)
}

// keep has the manager find messages at its start that the hub had handed it to keep, refused as busy.
func (r *queuedSwitchRig) keep(state string, ids ...string) {
	r.t.Helper()
	now, kept := time.Now().UTC(), []undelivered.KeptMessage{}
	for _, id := range ids {
		kept = append(kept, undelivered.KeptMessage{ID: id, Machine: "server", Session: "busy-chat", Human: true, At: now, State: state, Attempts: 1, NextAt: now,
			Params: map[string]any{"text": id + " words", "client_msg_id": id}})
	}
	r.close()
	must(r.t, r.d.PutSetting(r.t.Context(), "assistant.undelivered", map[string][]undelivered.KeptMessage{"busy-chat": kept}))
	r.open(nil)
	r.restart(nil)
}

func (r *queuedSwitchRig) wantAside(ids ...string) {
	r.t.Helper()
	r.wantSent() // first: a delivery is the finding
	r.until("the messages to be set aside", func() bool {
		m := r.undelivered()
		for _, id := range ids {
			if m[id].State != proto.UndeliveredFailed {
				return false
			}
		}
		return true
	})
	r.wantSent()
	r.wantUnsent(ids...)
}

// The manager heard of m1 while op-1 waited, and nothing of it went in. Its app, or the manager that kept it, tries it
// again by itself after op-1 failed: no connection gets it until its owner sends it again.
func TestQueuedSwitchFirstHeardMessageKeepsItsChoice(t *testing.T) {
	setUp := func(t *testing.T, more ...string) *queuedSwitchRig {
		r := newQueuedSwitchRig(t)
		r.queue("op-1", "fallback", "new-model")
		for _, id := range append([]string{"m1"}, more...) {
			r.hear("busy-chat", id)
		}
		r.failSwitch("op-1")
		return r
	}
	once := func(r *queuedSwitchRig) {
		r.t.Helper()
		r.retry("m1")
		r.wantSent("m1>busy-chat")
		if !r.retry("m1") {
			r.t.Fatal("a press after the delivery is taken for a new retry")
		}
		r.wantSent("m1>busy-chat")
		r.wantTexts()
	}
	t.Run("asked for again by the app", func(t *testing.T) {
		r := setUp(t)
		r.hear("busy-chat", "m1")
		r.send("m1")
		r.wantAside("m1")
		once(r)
		r.send("m1") // its app, which missed the answer
		r.wantSent("m1>busy-chat")
	})
	t.Run("over a restart", func(t *testing.T) {
		r := setUp(t)
		r.restart(nil)
		r.hear("busy-chat", "m1")
		r.send("m1")
		r.wantAside("m1")
		once(r)
	})
	t.Run("behind other messages", func(t *testing.T) {
		r := setUp(t, "m2", "m3")
		r.send("m1")
		r.send("m3")
		r.wantAside("m1", "m3")
		once(r)
	})
	t.Run("kept as busy and tried by the manager", func(t *testing.T) {
		r := setUp(t)
		r.keep(proto.UndeliveredWaiting, "m1")
		r.wantAside("m1")
		once(r)
	})
	t.Run("a second switch failed too", func(t *testing.T) {
		r := setUp(t)
		r.again()
		r.queueAt(1, "op-2")
		r.hear("busy-chat", "m1")
		r.failSwitch("op-2")
		r.keep(proto.UndeliveredWaiting, "m1")
		r.wantAside("m1")
		once(r)
	})
	t.Run("another target chosen since", func(t *testing.T) {
		r := setUp(t)
		r.again()
		r.queueAt(1, "op-2")
		r.hear("busy-chat", "m1")
		r.send("m1")
		r.wantSent()
		r.setTurn(proto.StatusIdle)
		r.until("the new connection", func() bool { return r.state().Epoch == 2 })
		r.wantAside("m1")
		r.retry("m1")
		r.wantSent("m1>prepared-chat-1")
		r.wantTexts()
	})
	t.Run("kept, and its owner presses Retry", func(t *testing.T) {
		r := setUp(t)
		r.keep(proto.UndeliveredFailed, "m1")
		r.retry("m1") // the manager takes it out of what it kept, and the conversation says why it was not sent
		r.wantAside("m1")
		once(r)
	})
}

// wentTo is where the computer got words, in order.
func (r *queuedSwitchRig) wentTo(words string) (to []string) {
	r.hub.callMu.Lock()
	defer r.hub.callMu.Unlock()
	for i, text := range r.hub.texts {
		if strings.Contains(text, words) {
			_, session, _ := strings.Cut(r.hub.sent[i], ">")
			to = append(to, session)
		}
	}
	return to
}

func (r *queuedSwitchRig) wantWentTo(words string, want ...string) {
	r.t.Helper()
	r.until(words, func() bool { return len(r.wentTo(words)) >= len(want) })
	from := r.d.sweeps.Load()
	r.until("three more passes", func() bool { return r.d.sweeps.Load() >= from+3 })
	if got := r.wentTo(words); !slices.Equal(got, want) {
		r.t.Fatalf("%q went to %v, want %v", words, got, want)
	}
}

// What was not sent for a switch that failed goes in by itself, once, as before.
func TestQueuedSwitchFirstHeardMessageOrdinaryWays(t *testing.T) {
	for name, tc := range map[string]struct {
		do   func(*queuedSwitchRig)
		sent []string
	}{
		"cancelled": {func(r *queuedSwitchRig) {
			r.queue("op-1", "fallback", "new-model")
			r.hear("busy-chat", "m1")
			r.putAway("op-1")
			r.keep(proto.UndeliveredWaiting, "m1")
		}, []string{"m1>busy-chat"}},
		"switched": {func(r *queuedSwitchRig) {
			r.queue("op-1", "fallback", "new-model")
			r.hear("busy-chat", "m1")
			r.send("m1")
			r.setTurn(proto.StatusIdle)
		}, []string{"m1>prepared-chat-1"}},
		"never switched": {func(r *queuedSwitchRig) {
			r.hear("busy-chat", "m1")
			r.keep(proto.UndeliveredWaiting, "m1")
		}, []string{"m1>busy-chat"}},
		"heard before the switch was chosen": {func(r *queuedSwitchRig) {
			r.hear("busy-chat", "m1")
			r.queue("op-1", "fallback", "new-model")
			r.failSwitch("op-1")
			r.send("m1")
		}, []string{"m1>busy-chat"}},
		"first heard after the failure": {func(r *queuedSwitchRig) {
			r.queue("op-1", "fallback", "new-model")
			r.failSwitch("op-1")
			r.hear("busy-chat", "m1")
			r.send("m1")
		}, []string{"m1>busy-chat"}},
		"the same id in another conversation": {func(r *queuedSwitchRig) {
			r.queue("op-1", "fallback", "new-model")
			r.hear("busy-chat", "m1")
			r.failSwitch("op-1")
			r.hear("fresh-chat", "m1")
			r.sendTo("fresh-chat", "m1")
		}, []string{"m1>fresh-chat"}},
		"a relay of Persona's own": {func(r *queuedSwitchRig) {
			r.queue("op-1", "fallback", "new-model")
			r.failSwitch("op-1")
			must(r.t, r.s.Call(r.t.Context(), "server", assistant.DeviceAssistantSend, map[string]any{"session_id": "busy-chat", "text": "relayed", "once_id": "relay-1"}, nil))
		}, []string{proto.SegmentOnceIDPrefix + "relay-1>busy-chat"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newQueuedSwitchRig(t)
			tc.do(r)
			r.wantSent(tc.sent...)
		})
	}
}

// A message whose choice cannot be saved is refused before anything is sent, and the book does not grow with those
// the conversation's queue has.
func TestQueuedSwitchFirstHeardMessageIsNotedOrRefused(t *testing.T) {
	r := newQueuedSwitchRig(t)
	noted := func() int {
		var state convswitch.ConversationSwitchState
		_, err := r.d.Setting(context.Background(), convswitch.SwitchesKey, &state)
		must(t, err)
		return len(state.Sends["busy-chat"])
	}
	r.queue("op-1", "fallback", "new-model")
	r.d.noBook.Store(true)
	err := r.ask("busy-chat", "m1")
	r.d.noBook.Store(false)
	if !isBusyRefusal(err) {
		t.Fatalf("an unreadable book: %v", err)
	}
	for _, id := range []string{"m2", "m3", "m4"} {
		r.hear("busy-chat", id)
		r.hear("busy-chat", id)
		r.send(id)
		if n := noted(); n != 1 {
			t.Fatalf("%d messages noted after %s, want only the last", n, id)
		}
	}
	r.setTurn(proto.StatusIdle)
	r.wantSent("m2>prepared-chat-1", "m3>prepared-chat-1", "m4>prepared-chat-1")
}
