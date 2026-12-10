//go:build !assistant_shard || assistant_models

package assistant

import (
	"testing"
	"time"
)

// A usage-limit fallback's batch is due at its restore, or at its deadline while its forward switch waits in the busy
// queue; it is pending while its continuation is still to hand over, which no item state shows.
func TestLimitFallbackDueAndPending(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	item := func(outcome string) []conversationSwitchItem {
		return []conversationSwitchItem{{Machine: "server", ConversationID: "main-chat", Outcome: outcome}}
	}
	fb := func(done, continued bool, restoreAt time.Time) *conversationSwitchFallback {
		return &conversationSwitchFallback{ResetsAt: now.Add(time.Hour), RestoreAt: restoreAt, Done: done, Continued: continued}
	}
	state := conversationSwitchState{Batches: []conversationSwitchBatch{
		{ID: "a", Items: item(conversationSwitchSwitched), Fallback: fb(false, true, now.Add(3*time.Hour))},
		{ID: "b", Items: item(conversationSwitchSwitched), Fallback: fb(false, true, now.Add(2*time.Hour))},
		{ID: "c", Items: item(conversationSwitchSwitched), Fallback: fb(true, true, now)},
		{ID: "d", Items: item(conversationSwitchSwitched)},
	}}
	if got := limitFallbackDue(state); !got.Equal(now.Add(2 * time.Hour)) {
		t.Fatalf("due: %v", got)
	}
	if limitFallbackPending(state) {
		t.Fatal("pending with every continuation handed over")
	}
	state.Batches[0].Fallback.Continued = false
	if !limitFallbackPending(state) {
		t.Fatal("a continuation still to hand over is not pending")
	}
	if got := limitFallbackDue(conversationSwitchState{}); !got.IsZero() {
		t.Fatalf("due with no fallback: %v", got)
	}
}
