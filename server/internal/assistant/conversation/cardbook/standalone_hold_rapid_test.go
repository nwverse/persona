package cardbook

import (
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestRapidStandaloneHoldInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		const (
			hold    = 5 * time.Minute
			busyMax = time.Hour
		)
		holds := NewHolds(hold, busyMax, 2)
		notDead := func(string) bool { return false }

		bounded := rapid.Bool().Draw(rt, "bounded")
		unattended := !bounded && rapid.Bool().Draw(rt, "unattended")
		expiryMin := rapid.Int64Range(3, 180).Draw(rt, "expiryMin")
		isInternalQ := rapid.Bool().Draw(rt, "isInternalQ")

		var b Book
		var ix proto.Interaction
		if isInternalQ {
			ix = question("ix_rapid")
			ix.ToolName = "ask_user"
		} else {
			ix = permission("ix_rapid")
		}
		ix.ExpiresAt = start.Add(time.Duration(expiryMin) * time.Minute)
		c := put(&b, ix)

		rev := NewReview("", "mac", "rev")
		if bounded {
			rev = rev.For(hold, time.Second)
		}
		if unattended {
			rev = rev.Unattended()
		}
		if _, got := b.RouteReview(ix, rev, start); got != RouteAttached {
			rt.Fatalf("RouteReview = %v, want RouteAttached", got)
		}
		if unattended {
			c.route.MarkDeliveredAt(start, false)
		}

		initialUntil := c.route.StandaloneUntil()
		heldAt := c.route.Held()
		maxBoundedUntil := ix.ExpiresAt
		if bounded {
			if cap := heldAt.Add(busyMax); cap.Before(maxBoundedUntil) {
				maxBoundedUntil = cap
			}
			safetyCap := ix.ExpiresAt.Add(-cardpolicy.ChainExpirySafety)
			if safetyCap.Before(initialUntil) {
				safetyCap = initialUntil
			}
			if safetyCap.Before(maxBoundedUntil) {
				maxBoundedUntil = safetyCap
			}
		}

		now := start
		shownCount := 0
		releasedExplicitly := false
		steps := rapid.IntRange(4, 16).Draw(rt, "steps")

		for i := 0; i < steps; i++ {
			stepSec := rapid.Int64Range(1, 900).Draw(rt, "stepSec")
			now = now.Add(time.Duration(stepSec) * time.Second)
			action := rapid.IntRange(0, 5).Draw(rt, "action")

			switch action {
			case 0, 1: // busy tick
				working := &sessionList{state: map[string]string{c.route.At(): stateWorking}}
				if c.route == nil {
					continue
				}
				out := b.AdvanceOverdue(now, holds, working, notDead, "", anyone)
				if len(out.Shown) > 0 {
					shownCount += len(out.Shown)
					if shownCount > 1 {
						rt.Fatalf("card shown more than once (%d)", shownCount)
					}
					if !now.Before(ix.ExpiresAt) {
						rt.Fatalf("expired card shown at %v (ExpiresAt=%v)", now, ix.ExpiresAt)
					}
					continue
				}
				if c.route == nil {
					continue
				}
				// Normal pause must never change Held.
				if !c.route.Held().Equal(heldAt) {
					rt.Fatalf("pause mutated Held: got %v, want %v", c.route.Held(), heldAt)
				}
				if releasedExplicitly && now.Before(ix.ExpiresAt) {
					rt.Fatalf("explicitly released card was re-held at %v (until=%v)", now, c.route.StandaloneUntil())
				}
				until := c.route.StandaloneUntil()
				if until.After(ix.ExpiresAt) {
					rt.Fatalf("StandaloneUntil %v exceeded ExpiresAt %v", until, ix.ExpiresAt)
				}
				if bounded && until.After(maxBoundedUntil) {
					rt.Fatalf("bounded StandaloneUntil %v exceeded cap %v (held=%v busyMax=%v expires=%v)",
						until, maxBoundedUntil, heldAt, busyMax, ix.ExpiresAt)
				}

			case 2: // idle tick
				if c.route == nil {
					continue
				}
				idle := &sessionList{state: map[string]string{c.route.At(): "idle"}}
				out := b.AdvanceOverdue(now, holds, idle, notDead, "", anyone)
				if len(out.Shown) > 0 {
					shownCount += len(out.Shown)
					if shownCount > 1 {
						rt.Fatalf("card shown more than once (%d)", shownCount)
					}
					if !now.Before(ix.ExpiresAt) {
						rt.Fatalf("expired card shown at %v (ExpiresAt=%v)", now, ix.ExpiresAt)
					}
				} else if releasedExplicitly && now.Before(ix.ExpiresAt) {
					rt.Fatalf("explicitly released card was not shown while idle at %v", now)
				}

			case 3: // explicit failed unattended release
				if c.route == nil || !unattended || releasedExplicitly {
					continue
				}
				w := NewWake(ix.ID, c.route.At(), ix.CreatedAt, c.route.RoutedAt(), false)
				if _, carried, rel := b.AfterWake(w, true, now); carried && rel {
					releasedExplicitly = true
				}

			case 4: // failed Transfer + busy tick + UndoTransfer
				if c.route == nil || shownCount > 0 || releasedExplicitly {
					continue
				}
				before := c.route.Snapshot()
				failed := b.Transfer("xfer_next", now, func(todo, _ string, _ proto.Interaction) string { return "todo-rapid" })
				if len(failed.Moves) == 0 {
					continue
				}
				busy := &sessionList{state: map[string]string{"xfer_next": stateWorking}}
				// Advance slightly while busy; a pause alone must not block UndoTransfer.
				out := b.AdvanceOverdue(now.Add(time.Second), holds, busy, notDead, "", anyone)
				if len(out.Shown) > 0 {
					shownCount += len(out.Shown)
					continue
				}
				b.UndoTransfer(failed)
				if !reflect.DeepEqual(c.route.Snapshot(), before) {
					rt.Fatalf("UndoTransfer failed after busy tick: got %+v, want %+v", c.route.Snapshot(), before)
				}

			case 5: // failed TakeOver + busy tick + PutBack
				if c.route == nil || shownCount > 0 || releasedExplicitly || !now.Before(c.route.StandaloneUntil()) {
					continue
				}
				before := c.route.Snapshot()
				oldAt := c.route.At()
				w := NewWake(ix.ID, oldAt, ix.CreatedAt, c.route.RoutedAt(), false)
				found, _, taken := b.TakeOver(w, ix, "mac", NewReviewer("main_take", "mac", ""), "mac", b.Ownership(), now, func(a, b string) bool { return a == b })
				if found != TakeoverQueue {
					continue
				}
				busy := &sessionList{state: map[string]string{"main_take": stateWorking}}
				out := b.AdvanceOverdue(now.Add(time.Second), holds, busy, notDead, "", anyone)
				if len(out.Shown) > 0 {
					shownCount += len(out.Shown)
					continue
				}
				b.PutBack(taken)
				if !reflect.DeepEqual(c.route.Snapshot(), before) {
					rt.Fatalf("PutBack failed after busy tick: got %+v, want %+v", c.route.Snapshot(), before)
				}
			}

			if c.route == nil {
				break
			}
		}
	})
}
