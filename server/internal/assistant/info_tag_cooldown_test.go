//go:build !assistant_shard || assistant_cards_views

package assistant

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A deterministic "model is not supported" 400 trips the shared (provider, model) terminal cooldown on the first
// tagging attempt. Later info.tag runs for ANY conversation skip the HTTP call while it is cooling down and do not
// inflate that conversation's own failure streak: the global model condition must not burn each sid's cap, and the
// turn stays waiting for the half-open recovery probe (the same backoff shape as inbox_triage's rule retry).
func TestInfoTagTerminalCooldownSkipsWithoutPerSidCap(t *testing.T) {
	s, f, _ := infoUseService(t)
	sid := "qa-main"
	// The default 15m term is open for the whole test (no clock advances), which is all the skip assertion needs.
	f.setSessions("qa-machine", proto.Session{SessionID: sid, Assistant: true, Status: proto.StatusIdle, Space: ""})
	f.setItems(
		proto.Item{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Tag this turn."},
		proto.Item{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "Reply."},
		proto.Item{ID: "d1", Role: "system", Kind: "turn_duration"},
	)
	f.mu.Lock()
	f.infoTagFails = true
	f.infoTagFailBody = `{"type":"invalid_request_error","error":{"type":"invalid_request_error","message":"Codex: The 'gpt-6.1-sol' model is not supported when using Codex with a ChatGPT account."}}`
	f.mu.Unlock()

	run := func() bool {
		return infoTagOf(s).Latest("qa-machine", sid, time.Minute)(t.Context())
	}

	// First attempt reaches the model and fails with the classified terminal error: the turn stays unsettled and
	// the per-conversation streak records one failure.
	if run() {
		t.Fatal("first terminal failure must leave the turn unsettled")
	}
	if got := f.infoTagCalls(); got != 1 {
		t.Fatalf("infoTagCalls after first run = %d, want 1", got)
	}
	if fails := s.infoTags.Failures(sid); fails != 1 {
		t.Fatalf("per-sid failures after first run = %d, want 1", fails)
	}

	// The cooldown is now open: repeated Latest runs (and a second conversation) must not send another request and
	// must not add to the sid's failure streak.
	for range 3 {
		if run() {
			t.Fatal("cooldown skip must leave the turn unsettled")
		}
	}
	if got := f.infoTagCalls(); got != 1 {
		t.Fatalf("infoTagCalls during cooldown = %d, want still 1", got)
	}
	if fails := s.infoTags.Failures(sid); fails != 1 {
		t.Fatalf("per-sid failures during cooldown = %d, want still 1", fails)
	}
}
