//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"strings"
	"testing"
	"time"
)

// The wake cap exists to stop one broadcast waking every conversation. The owner's main conversation and a
// direction leader fan out by role and are exempt; ordinary conversations keep the cap.
func TestFanoutCapExemptsMainAndDirectionLeader(t *testing.T) {
	fanoutBubble(t, time.Minute, func(t *testing.T, st Store, f *fakeHub) {
		s, ctx, _ := newFanoutTestService(t, st, f, "lead", "lead1", "lead2", "lead3")
		setSettings(t, s, func(v *Settings) { v.Leaders = []string{"lead"} })

		send := func(sender, target string) string {
			out, err := s.toolConversationSend(ctx, sender, []byte(`{"id":"`+target+`","text":"ping `+target+`"}`))
			if err != nil {
				t.Fatalf("%s -> %s: %v", sender, target, err)
			}
			return out
		}

		// Main wakes three distinct conversations immediately, without a deferred cap wait.
		for _, id := range []string{"lead1", "lead2", "lead3"} {
			if out := send("main", id); !strings.Contains(out, "Sent to") {
				t.Fatalf("main send to %s was held by the cap: %q", id, out)
			}
		}
		if waits := fanoutWaitsOf(t, s); len(waits) != 0 {
			t.Fatalf("main must not queue fanout waits: %+v", waits)
		}

		// A direction leader is exempt as well.
		for _, id := range []string{"lead1", "lead2", "lead3"} {
			if out := send("lead", id); !strings.Contains(out, "Sent to") {
				t.Fatalf("leader send to %s was held by the cap: %q", id, out)
			}
		}
		if waits := fanoutWaitsOf(t, s); len(waits) != 0 {
			t.Fatalf("a leader must not queue fanout waits: %+v", waits)
		}

		// An ordinary conversation still hits the cap at the third distinct target.
		if out := send("fanout-sender", "lead1"); !strings.Contains(out, "Sent to") {
			t.Fatalf("ordinary first target should go immediately: %q", out)
		}
		if out := send("fanout-sender", "lead2"); !strings.Contains(out, "Sent to") {
			t.Fatalf("ordinary second target should go immediately: %q", out)
		}
		if out := send("fanout-sender", "lead3"); !strings.Contains(out, "Kept for") {
			t.Fatalf("ordinary third target must be kept by the cap: %q", out)
		}
		if waits := fanoutWaitsOf(t, s); len(waits) != 1 {
			t.Fatalf("the ordinary sender keeps one deferred wait, got %d", len(waits))
		}
	})
}

// An exempt sender's recovered deferred wake takes its slot without recording against the cap.
func TestExemptQuietWakeTakesSlotWithoutCounting(t *testing.T) {
	fanoutBubble(t, time.Minute, func(t *testing.T, st Store, f *fakeHub) {
		s, _, _ := newFanoutTestService(t, st, f, "lead3")
		w := &quietWake{relayReceiver: relayReceiver{s: s, to: "lead3", now: time.Now()}, sender: "main", exempt: true}
		if _, ok := w.TakeSlot(); !ok {
			t.Fatal("exempt wake must take its slot")
		}
		if got := s.sendFanout.SenderWindow("main", time.Now()); len(got) != 0 {
			t.Fatalf("exempt slot recorded against the cap: %+v", got)
		}
	})
}
