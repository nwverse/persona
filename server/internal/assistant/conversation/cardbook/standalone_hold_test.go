package cardbook

import (
	"testing"
	"time"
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
			t.Fatalf("released while working before expiry: %+v", out.Shown)
		}
		b.mu.Lock()
		until := b.cards[ix.ID].route.StandaloneUntil()
		b.mu.Unlock()
		if until.After(ix.ExpiresAt) {
			t.Fatalf("StandaloneUntil = %v, exceeded ExpiresAt %v", until, ix.ExpiresAt)
		}
		out = b.AdvanceOverdue(ix.ExpiresAt, holds, working, notDead, "", anyone)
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
}
