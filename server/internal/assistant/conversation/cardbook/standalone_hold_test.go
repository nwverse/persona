package cardbook

import (
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestStandaloneHoldPausesWhileReviewerWorking(t *testing.T) {
	const (
		hold    = 5 * time.Minute
		busyMax = time.Hour
	)
	holds := NewHolds(hold, busyMax, 2)
	notDead := func(string) bool { return false }

	t.Run("pauses while working and finishes hold after idle", func(t *testing.T) {
		var b Book
		ix := question("ix_pause")
		ix.ExpiresAt = start.Add(2 * time.Hour)
		put(&b, ix)
		if _, got := b.RouteReview(ix, NewReview("", "mac", "rev").For(hold, time.Second), start); got != RouteAttached {
			t.Fatalf("RouteReview = %v, want RouteAttached", got)
		}
		working := &sessionList{state: map[string]string{"rev": stateWorking}}
		idle := &sessionList{state: map[string]string{"rev": "idle"}}

		// Tick past the original hold while the reviewer is working: must stay held.
		out := b.AdvanceOverdue(start.Add(2*hold), holds, working, notDead, "", anyone)
		if len(out.Shown) != 0 {
			t.Fatalf("released while reviewer working: %+v", out.Shown)
		}
		// Another busy tick pushes the hold window forward again.
		pausedAt := start.Add(3 * hold)
		out = b.AdvanceOverdue(pausedAt, holds, working, notDead, "", anyone)
		if len(out.Shown) != 0 {
			t.Fatalf("released on repeated busy tick: %+v", out.Shown)
		}
		// Reviewer becomes idle: the card must remain held for the remaining hold duration.
		out = b.AdvanceOverdue(pausedAt.Add(hold-time.Second), holds, idle, notDead, "", anyone)
		if len(out.Shown) != 0 {
			t.Fatalf("released before hold elapsed after idle: %+v", out.Shown)
		}
		out = b.AdvanceOverdue(pausedAt.Add(hold), holds, idle, notDead, "", anyone)
		if len(out.Shown) != 1 || out.Shown[0].ID != ix.ID {
			t.Fatalf("Shown = %+v, want [%s]", out.Shown, ix.ID)
		}
	})

	t.Run("releases after busyMax when reviewer stays stuck", func(t *testing.T) {
		var b Book
		ix := question("ix_stuck")
		ix.ExpiresAt = start.Add(2 * time.Hour)
		put(&b, ix)
		if _, got := b.RouteReview(ix, NewReview("", "mac", "rev").For(hold, time.Second), start); got != RouteAttached {
			t.Fatalf("RouteReview = %v, want RouteAttached", got)
		}
		working := &sessionList{state: map[string]string{"rev": stateWorking}}

		out := b.AdvanceOverdue(start.Add(busyMax-time.Second), holds, working, notDead, "", anyone)
		if len(out.Shown) != 0 {
			t.Fatalf("released before busyMax: %+v", out.Shown)
		}
		out = b.AdvanceOverdue(start.Add(busyMax), holds, working, notDead, "", anyone)
		if len(out.Shown) != 1 || out.Shown[0].ID != ix.ID {
			t.Fatalf("stuck reviewer not released at busyMax: Shown = %+v", out.Shown)
		}
	})

	t.Run("short-lived bounded card keeps safety window before ExpiresAt", func(t *testing.T) {
		var b Book
		ix := permission("ix_short")
		ix.ExpiresAt = start.Add(6 * time.Minute)
		put(&b, ix)
		if _, got := b.RouteReview(ix, NewReview("", "mac", "rev").For(hold, time.Second), start); got != RouteAttached {
			t.Fatalf("RouteReview = %v, want RouteAttached", got)
		}
		working := &sessionList{state: map[string]string{"rev": stateWorking}}
		idle := &sessionList{state: map[string]string{"rev": "idle"}}

		// Busy for 3m: pause must be clamped so owner keeps ChainExpirySafety before ExpiresAt.
		out := b.AdvanceOverdue(start.Add(3*time.Minute), holds, working, notDead, "", anyone)
		if len(out.Shown) != 0 {
			t.Fatalf("released while working before safety window: %+v", out.Shown)
		}
		safetyCap := ix.ExpiresAt.Add(-cardpolicy.ChainExpirySafety)
		b.mu.Lock()
		until := b.cards[ix.ID].route.StandaloneUntil()
		b.mu.Unlock()
		if until.After(safetyCap) {
			t.Fatalf("StandaloneUntil = %v, exceeded safetyCap %v (ExpiresAt=%v)", until, safetyCap, ix.ExpiresAt)
		}
		// Once idle (at the safety cap), the card must be released before ExpiresAt.
		out = b.AdvanceOverdue(safetyCap, holds, idle, notDead, "", anyone)
		if len(out.Shown) != 1 || out.Shown[0].ID != ix.ID {
			t.Fatalf("short-lived card not released before ExpiresAt: Shown = %+v", out.Shown)
		}
	})

	t.Run("never extends past ExpiresAt and does not release expired card", func(t *testing.T) {
		var b Book
		ix := question("ix_exp")
		ix.ExpiresAt = start.Add(10 * time.Minute)
		put(&b, ix)
		if _, got := b.RouteReview(ix, NewReview("", "mac", "rev").For(hold, time.Second), start); got != RouteAttached {
			t.Fatalf("RouteReview = %v, want RouteAttached", got)
		}
		working := &sessionList{state: map[string]string{"rev": stateWorking}}

		out := b.AdvanceOverdue(start.Add(6*time.Minute), holds, working, notDead, "", anyone)
		if len(out.Shown) != 0 {
			t.Fatalf("released while working before safety window: %+v", out.Shown)
		}
		safetyCap := ix.ExpiresAt.Add(-cardpolicy.ChainExpirySafety)
		b.mu.Lock()
		until := b.cards[ix.ID].route.StandaloneUntil()
		b.mu.Unlock()
		if until.After(safetyCap) {
			t.Fatalf("StandaloneUntil = %v, exceeded safetyCap %v", until, safetyCap)
		}
		// Inside the safety window, even a busy reviewer releases the card so the owner can answer.
		out = b.AdvanceOverdue(safetyCap, holds, working, notDead, "", anyone)
		if len(out.Shown) != 1 || out.Shown[0].ID != ix.ID {
			t.Fatalf("card not released at safety window while working: Shown = %+v", out.Shown)
		}
		// Re-test an already expired card directly: never shown.
		var b2 Book
		ix2 := question("ix_exp2")
		ix2.ExpiresAt = start.Add(10 * time.Minute)
		put(&b2, ix2)
		b2.RouteReview(ix2, NewReview("", "mac", "rev").For(hold, time.Second), start)
		out = b2.AdvanceOverdue(ix2.ExpiresAt, holds, working, notDead, "", anyone)
		if len(out.Shown) != 0 {
			t.Fatalf("released expired card: %+v", out.Shown)
		}
	})

	t.Run("idle reviewer matches original hold behavior", func(t *testing.T) {
		var b Book
		ix := question("ix_idle")
		ix.ExpiresAt = start.Add(2 * time.Hour)
		put(&b, ix)
		if _, got := b.RouteReview(ix, NewReview("", "mac", "rev").For(hold, time.Second), start); got != RouteAttached {
			t.Fatalf("RouteReview = %v, want RouteAttached", got)
		}
		idle := &sessionList{state: map[string]string{"rev": "idle"}}

		out := b.AdvanceOverdue(start.Add(hold-time.Second), holds, idle, notDead, "", anyone)
		if len(out.Shown) != 0 {
			t.Fatalf("released early while idle: %+v", out.Shown)
		}
		out = b.AdvanceOverdue(start.Add(hold), holds, idle, notDead, "", anyone)
		if len(out.Shown) != 1 || out.Shown[0].ID != ix.ID {
			t.Fatalf("idle reviewer not released at hold: Shown = %+v", out.Shown)
		}
	})

	t.Run("dead reviewer releases even if state reports working", func(t *testing.T) {
		var b Book
		ix := question("ix_dead")
		ix.ToolName = "ask_user"
		ix.ExpiresAt = start.Add(2 * time.Hour)
		put(&b, ix)
		if _, got := b.RouteReview(ix, NewReview("", "mac", "rev").For(hold, time.Second), start); got != RouteAttached {
			t.Fatalf("RouteReview = %v, want RouteAttached", got)
		}
		working := &sessionList{state: map[string]string{"rev": stateWorking}}
		dead := func(id string) bool { return id == "rev" }

		out := b.AdvanceOverdue(start.Add(time.Minute), holds, working, dead, "unreachable", anyone)
		if len(out.Shown) != 1 || out.Shown[0].ID != ix.ID {
			t.Fatalf("dead reviewer not released immediately: Shown = %+v", out.Shown)
		}
	})

	t.Run("unattended failed release is never re-held by a busy tick", func(t *testing.T) {
		var b Book
		ix := permission("ix_unattended_fail")
		ix.ExpiresAt = start.Add(2 * time.Hour)
		put(&b, ix)
		if _, got := b.RouteReview(ix, NewReview("", "mac", "rev").Unattended(), start); got != RouteAttached {
			t.Fatalf("RouteReview = %v, want RouteAttached", got)
		}
		b.mu.Lock()
		b.cards[ix.ID].route.MarkDeliveredAt(start, false)
		b.mu.Unlock()
		w := NewWake(ix.ID, "rev", ix.CreatedAt, start, false)
		if _, carried, released := b.AfterWake(w, true, start.Add(time.Minute)); !carried || !released {
			t.Fatalf("AfterWake = carried:%v released:%v, want true/true", carried, released)
		}
		working := &sessionList{state: map[string]string{"rev": stateWorking}}
		out := b.AdvanceOverdue(start.Add(2*time.Minute), holds, working, notDead, "", anyone)
		if len(out.Shown) != 1 || out.Shown[0].ID != ix.ID {
			t.Fatalf("failed unattended permission was re-held while reviewer working: Shown = %+v", out.Shown)
		}
	})

	t.Run("unbounded unattended permission stays held through expiry", func(t *testing.T) {
		var b Book
		ix := permission("ix_unattended_hold")
		ix.ExpiresAt = start.Add(2 * time.Hour)
		put(&b, ix)
		if _, got := b.RouteReview(ix, NewReview("", "mac", "rev").Unattended(), start); got != RouteAttached {
			t.Fatalf("RouteReview = %v, want RouteAttached", got)
		}
		working := &sessionList{state: map[string]string{"rev": stateWorking}}
		out := b.AdvanceOverdue(start.Add(busyMax+time.Minute), holds, working, notDead, "", anyone)
		if len(out.Shown) != 0 {
			t.Fatalf("unbounded unattended permission released early: %+v", out.Shown)
		}
	})

	t.Run("failed Transfer rolls back across a standalone busy pause", func(t *testing.T) {
		var b Book
		ix := question("ix_xfer_pause")
		ix.ExpiresAt = start.Add(2 * time.Hour)
		c := put(&b, ix)
		if _, got := b.RouteReview(ix, NewReview("", "mac", "lead").For(hold, time.Second), start); got != RouteAttached {
			t.Fatalf("RouteReview = %v, want RouteAttached", got)
		}
		before := c.route.Snapshot()
		failed := b.Transfer("next", start.Add(time.Minute), func(todo, _ string, _ proto.Interaction) string { return "todo-1" })
		busy := &sessionList{state: map[string]string{"next": stateWorking}}
		out := b.AdvanceOverdue(start.Add(2*time.Minute), holds, busy, notDead, "", anyone)
		if len(out.Shown) != 0 {
			t.Fatalf("released during busy pause: %+v", out.Shown)
		}
		b.UndoTransfer(failed)
		if !reflect.DeepEqual(c.route.Snapshot(), before) {
			t.Fatalf("UndoTransfer failed after standalone busy pause: got %+v, want %+v", c.route.Snapshot(), before)
		}
	})

	t.Run("failed TakeOver rolls back across a standalone busy pause", func(t *testing.T) {
		var b Book
		ix := question("ix_take_pause")
		ix.ExpiresAt = start.Add(2 * time.Hour)
		c := put(&b, ix)
		if _, got := b.RouteReview(ix, NewReview("", "mac", "gone").For(hold, time.Second), start); got != RouteAttached {
			t.Fatalf("RouteReview = %v, want RouteAttached", got)
		}
		before := c.route.Snapshot()
		w := NewWake(ix.ID, "gone", ix.CreatedAt, start, false)
		found, _, taken := b.TakeOver(w, ix, "mac", NewReviewer("main", "mac", ""), "mac", b.Ownership(), start.Add(time.Minute), func(a, b string) bool { return a == b })
		if found != TakeoverQueue {
			t.Fatalf("TakeOver = %v, want TakeoverQueue", found)
		}
		busy := &sessionList{state: map[string]string{"main": stateWorking}}
		out := b.AdvanceOverdue(start.Add(2*time.Minute), holds, busy, notDead, "", anyone)
		if len(out.Shown) != 0 {
			t.Fatalf("released during busy pause: %+v", out.Shown)
		}
		b.PutBack(taken)
		if !reflect.DeepEqual(c.route.Snapshot(), before) {
			t.Fatalf("PutBack failed after standalone busy pause: got %+v, want %+v", c.route.Snapshot(), before)
		}
	})
}
