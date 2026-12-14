package assistant

import (
	"context"
	"testing"
	"time"
)

// A terminal "model is not supported" answer trips the shared cooldown on the first triage call. The next triage
// call is short-circuited by the resolve gate (no HTTP request) and classified like a held connection
// (TriagePaused), so the item keeps its rule tier and is retried by the existing ruled backoff rather than burning
// one model failure per item per pass.
func TestInboxTriageTerminalCooldownSkipsRequestAndMapsPaused(t *testing.T) {
	model, client := newTriageModel(t, "unsupported", "")
	h, _ := admitHub(t, client)
	s := h.Service
	// The default 15m term stays open for the whole test (no clock advances).

	ctx := context.Background()
	hello := s.hello(ctx)
	input := "Alice：在吗"
	rules := ""

	first := s.triageModelIn(ctx, input, rules, 90*time.Second, hello)
	if first.state != triageFailed {
		t.Fatalf("first terminal failure state = %q, want %q", first.state, triageFailed)
	}
	if calls := model.asked(); len(calls) != 1 {
		t.Fatalf("first pass calls = %d, want 1", len(calls))
	}

	second := s.triageModelIn(ctx, input, rules, 90*time.Second, hello)
	if second.state != triagePaused {
		t.Fatalf("cooldown skip state = %q, want %q (held/paused semantics)", second.state, triagePaused)
	}
	if calls := model.asked(); len(calls) != 1 {
		t.Fatalf("calls after cooldown skip = %d, want still 1 (the resolve gate must not send)", len(calls))
	}
}
