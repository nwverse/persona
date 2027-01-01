//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// The wake cap exists to stop one broadcast waking every conversation. The owner's main conversation and a
// direction leader fan out by role and are exempt; ordinary conversations keep the cap.
func TestFanoutCapExemptsMainAndDirectionLeader(t *testing.T) {
	fanoutBubble(t, time.Minute, func(t *testing.T, st Store, f *fakeHub) {
		s, ctx, _ := newFanoutTestService(t, st, f, "lead", "lead1", "lead2", "lead3")
		change, err := s.setLeaders(ctx, json.RawMessage(`["lead"]`))
		if err != nil {
			t.Fatalf("set leaders: %v", err)
		}
		if change.apply != nil {
			if _, err := change.apply(ctx); err != nil {
				t.Fatalf("apply leaders: %v", err)
			}
		}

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
