package taskapp

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func hooksCard(todo, machine string, at time.Time) proto.Interaction {
	return proto.Interaction{ID: "codex-start-sample", MachineID: machine, Kind: proto.IxQuestion, ToolName: proto.ToolCodexStartHooks,
		Private: true, Reversible: new(false), CreatedAt: at, StartTodo: wireids.TodoID(todo)}
}

// Only the to-do's own start call out with the card's computer takes the claim; the claim never stays on the card,
// and the mark ends with the call.
func TestHooksReviewClaimNeedsTheStartCallOutWithThatComputer(t *testing.T) {
	b := NewStartClaims()
	var changes atomic.Int32
	b.OnInFlightChange(func() { changes.Add(1) })
	at := time.Date(2026, 12, 27, 19, 0, 0, 0, time.UTC)

	if ix := b.NoteHooksReview(hooksCard("todo_a", "m1", at)); ix.StartTodo != "" || !b.HooksReviewSince("todo_a").IsZero() {
		t.Fatalf("a claim with no call out: %+v", ix)
	}
	done := b.Calling(context.Background(), "todo_a", "m1", map[string]any{})
	for name, ix := range map[string]proto.Interaction{
		"another computer": hooksCard("todo_a", "m2", at),
		"another to-do":    hooksCard("todo_b", "m1", at),
		"not private":      func() proto.Interaction { ix := hooksCard("todo_a", "m1", at); ix.Private = false; return ix }(),
		"another tool":     func() proto.Interaction { ix := hooksCard("todo_a", "m1", at); ix.ToolName = "ask_user"; return ix }(),
		"not a question":   func() proto.Interaction { ix := hooksCard("todo_a", "m1", at); ix.Kind = proto.IxPermission; return ix }(),
	} {
		if got := b.NoteHooksReview(ix); got.StartTodo != "" || !b.HooksReviewSince("todo_a").IsZero() {
			t.Fatalf("%s: took the claim (%+v)", name, got)
		}
	}
	if changes.Load() != 0 {
		t.Fatalf("changes without a mark: %d", changes.Load())
	}
	got := b.NoteHooksReview(hooksCard("todo_a", "m1", at))
	if got.StartTodo != "" || got.TodoID != "" || !b.HooksReviewSince("todo_a").Equal(at) || changes.Load() != 1 {
		t.Fatalf("claim: card=%+v since=%v changes=%d", got, b.HooksReviewSince("todo_a"), changes.Load())
	}
	// A reconnect sends the same card again: the first time stays.
	b.NoteHooksReview(hooksCard("todo_a", "m1", at.Add(time.Minute)))
	if !b.HooksReviewSince("todo_a").Equal(at) || changes.Load() != 1 {
		t.Fatalf("resent card moved the mark: %v", b.HooksReviewSince("todo_a"))
	}
	// A later call for the same to-do replaces this one: the earlier call's end leaves it alone.
	next := b.Calling(context.Background(), "todo_a", "m1", map[string]any{})
	done()
	if !b.HooksReviewSince("todo_a").IsZero() {
		t.Fatal("a new call inherited the old mark")
	}
	b.NoteHooksReview(hooksCard("todo_a", "m1", at))
	next()
	if !b.HooksReviewSince("todo_a").IsZero() || changes.Load() != 3 {
		t.Fatalf("mark outlived its call: since=%v changes=%d", b.HooksReviewSince("todo_a"), changes.Load())
	}
}

func TestCallingSendsTheReplyBudget(t *testing.T) {
	b := NewStartClaims()
	params := map[string]any{}
	b.Calling(context.Background(), "todo_a", "m1", params)()
	if _, ok := params["reply_within_ms"]; ok {
		t.Fatalf("no deadline, yet a budget: %v", params)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	b.Calling(ctx, "todo_a", "m1", params)()
	ms, _ := params["reply_within_ms"].(int64)
	if ms <= (4*time.Minute+50*time.Second).Milliseconds() || ms > (5*time.Minute).Milliseconds() {
		t.Fatalf("reply_within_ms = %v", params["reply_within_ms"])
	}
}
