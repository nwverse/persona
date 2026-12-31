package codexdaemon_test

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"pgregory.net/rapid"
)

func TestExitBookGraceFlapReleaseTransientAndUnload(t *testing.T) {
	b := codexdaemon.NewExitBook()
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	b.SetClock(func() time.Time { return now })
	b.SetTiming(5*time.Second, 2*time.Second, 10*time.Second, 60*time.Second)

	const id = "01900000-0000-7000-8000-000000000010"
	// Observed live in pane.
	if exited := b.Observe(map[string]codexdaemon.LiveThread{id: codexdaemon.NewLiveThread("srv1", "/codex")}, now, nil); len(exited) != 0 {
		t.Fatalf("live thread exited: %v", exited)
	}
	// Disappears from pane, then flaps back before grace expires.
	now = now.Add(time.Second)
	if exited := b.Observe(nil, now, nil); len(exited) != 0 || b.IsExited(id) {
		t.Fatalf("exited before grace: %v", exited)
	}
	now = now.Add(3 * time.Second)
	if exited := b.Observe(map[string]codexdaemon.LiveThread{id: codexdaemon.NewLiveThread("srv1", "/codex")}, now, nil); len(exited) != 0 || b.IsExited(id) {
		t.Fatalf("flapped thread marked exited: %v", exited)
	}

	// Capture JoinFence before grace expires to verify P1-3 writeback guard.
	exitedBefore, fenceEpoch := b.JoinFence(id)
	if exitedBefore || !b.CanRememberJoin(id, fenceEpoch) {
		t.Fatalf("live thread fence rejected remember: exited=%v", exitedBefore)
	}

	// Exits again and stays gone past grace.
	now = now.Add(time.Second)
	b.Observe(nil, now, nil)
	now = now.Add(4 * time.Second)
	if exited := b.Observe(nil, now, nil); len(exited) != 0 || b.IsExited(id) {
		t.Fatalf("exited early at 4s: %v", exited)
	}
	now = now.Add(time.Second)
	exited := b.Observe(nil, now, nil)
	if len(exited) != 1 || exited[0] != id || !b.IsExited(id) {
		t.Fatalf("expected exit at 5s grace, got %v (exited=%v)", exited, b.IsExited(id))
	}
	if b.CanRememberJoin(id, fenceEpoch) {
		t.Fatal("join started before grace expiry must not be allowed to persist config.Joined after grace")
	}

	// While busy (turn running), PlanRelease defers unsubscribe.
	due := b.PlanRelease(now, func(string, string, string) codexdaemon.ReleaseTarget {
		return codexdaemon.NewReleaseTarget(true, "srv1", "gen1", false, true, true)
	})
	if len(due) != 0 {
		t.Fatalf("busy thread scheduled for release: %v", due)
	}

	// Once idle, PlanRelease schedules unsubscribe.
	due = b.PlanRelease(now, func(string, string, string) codexdaemon.ReleaseTarget {
		return codexdaemon.NewReleaseTarget(true, "srv1", "gen1", true, true, true)
	})
	if len(due) != 1 || due[0] != id {
		t.Fatalf("idle exited thread not scheduled: %v", due)
	}

	// Simulate timeout/unanswered unsubscribe: retains exited state and backs off.
	if !b.StartRelease(id, "gen1", now) {
		t.Fatal("StartRelease failed")
	}
	if b.StartRelease(id, "gen1", now) {
		t.Fatal("concurrent StartRelease succeeded while busy")
	}
	b.EndRelease(id, "gen1", context.DeadlineExceeded, now)
	if !b.IsExited(id) {
		t.Fatal("failed unsubscribe cleared exited mark")
	}
	due = b.PlanRelease(now.Add(time.Second), func(string, string, string) codexdaemon.ReleaseTarget {
		return codexdaemon.NewReleaseTarget(true, "srv1", "gen1", true, true, true)
	})
	if len(due) != 0 {
		t.Fatalf("retried immediately during backoff: %v", due)
	}

	// After backoff elapses, retry succeeds and marks gen1 released.
	now = now.Add(20 * time.Second)
	due = b.PlanRelease(now, func(string, string, string) codexdaemon.ReleaseTarget {
		return codexdaemon.NewReleaseTarget(true, "srv1", "gen1", true, true, true)
	})
	if len(due) != 1 || due[0] != id {
		t.Fatalf("did not retry after backoff: %v", due)
	}
	if !b.StartRelease(id, "gen1", now) {
		t.Fatal("StartRelease after backoff failed")
	}
	b.EndRelease(id, "gen1", nil, now)

	// Same generation, still loaded and idle: both PlanRelease AND direct event-driven
	// StartRelease must reject duplicate unsubscribe on already-released gen1 (P1-5).
	if b.StartRelease(id, "gen1", now.Add(time.Second)) {
		t.Fatal("event-driven StartRelease bypassed releasedGen dedup on gen1")
	}
	due = b.PlanRelease(now.Add(time.Second), func(string, string, string) codexdaemon.ReleaseTarget {
		return codexdaemon.NewReleaseTarget(true, "srv1", "gen1", true, true, true)
	})
	if len(due) != 0 {
		t.Fatalf("spammed unsubscribe on already released generation: %v", due)
	}

	// Phone sends a message later -> transient join clears releasedGen -> once idle, releases again.
	b.NoteTransientJoin(id)
	due = b.PlanRelease(now.Add(2*time.Second), func(string, string, string) codexdaemon.ReleaseTarget {
		return codexdaemon.NewReleaseTarget(true, "srv1", "gen1", true, true, true)
	})
	if len(due) != 1 || due[0] != id {
		t.Fatalf("transient phone turn did not re-arm release once idle: %v", due)
	}

	// Once confirmed unloaded on a ready server, tracking is cleaned up.
	b.NoteUnloaded(id)
	if b.IsExited(id) || b.Tracked(id) {
		t.Fatal("unloaded thread remained tracked")
	}
}

func TestExitBookRetainsTrackingAcrossReconnectAndReadFailureAndPrunes(t *testing.T) {
	b := codexdaemon.NewExitBook()
	now := time.Date(2026, 12, 31, 11, 0, 0, 0, time.UTC)
	b.SetTiming(5*time.Second, 2*time.Second, 10*time.Second, 60*time.Second)

	const (
		id      = "01900000-0000-7000-8000-000000000020"
		otherID = "01900000-0000-7000-8000-000000000021"
	)
	b.Observe(map[string]codexdaemon.LiveThread{
		id:      codexdaemon.NewLiveThread("srv1", "/codex-a"),
		otherID: codexdaemon.NewLiveThread("srv2", "/codex-b"),
	}, now, nil)

	// Both panes exit.
	now = now.Add(time.Second)
	b.Observe(nil, now, nil)

	// Grace expires while srv1 is reconnecting (hasOwner=false, serverReady=false).
	now = now.Add(5 * time.Second)
	exited := b.Observe(nil, now, nil)
	if len(exited) != 2 {
		t.Fatalf("expected 2 exited threads, got %v", exited)
	}
	due := b.PlanRelease(now, func(tid, sid, _ string) codexdaemon.ReleaseTarget {
		if tid == id && sid != "srv1" {
			t.Errorf("lost remembered serverID: got %q", sid)
		}
		return codexdaemon.NewReleaseTarget(false, sid, "", true, false, false)
	})
	if len(due) != 0 {
		t.Fatalf("scheduled release while server disconnected: %v", due)
	}
	if !b.IsExited(id) || !b.Tracked(id) {
		t.Fatal("CRITICAL: exit tracking dropped while app-server was reconnecting during grace expiry")
	}

	// P1-1: Server reconnects (ready=true), thread/loaded/list contains id,
	// but initial thread/read fails (hasOwner=false, serverReady=true, stillLoaded=true).
	// Tracking MUST be retained!
	now = now.Add(time.Second)
	due = b.PlanRelease(now, func(tid, sid, _ string) codexdaemon.ReleaseTarget {
		if tid == id {
			return codexdaemon.NewReleaseTarget(false, sid, "gen2", false, true, true)
		}
		return codexdaemon.NewReleaseTarget(false, sid, "", true, false, false)
	})
	if len(due) != 0 {
		t.Fatalf("scheduled release before thread/read succeeded: %v", due)
	}
	if !b.IsExited(id) || !b.Tracked(id) {
		t.Fatal("P1-1: exit tracking dropped when thread/loaded/list still included thread after read failure")
	}

	// Next refresh thread/read succeeds -> MUST schedule unsubscribe on gen2!
	now = now.Add(time.Second)
	due = b.PlanRelease(now, func(tid, sid, _ string) codexdaemon.ReleaseTarget {
		if tid == id {
			return codexdaemon.NewReleaseTarget(true, "srv1", "gen2", true, true, true)
		}
		return codexdaemon.NewReleaseTarget(false, sid, "", true, false, false)
	})
	if len(due) != 1 || due[0] != id {
		t.Fatalf("after reconnect read succeeded, expected due=[%s], got %v", id, due)
	}

	// P2-1: Explicit home/server removal prunes srv2/codex-b without touching srv1/codex-a.
	b.Prune(func(h string) bool { return h == "/codex-b" }, map[string]bool{"srv2": true})
	if b.Tracked(otherID) {
		t.Fatal("P2-1: Prune did not remove explicitly removed home/server entry")
	}
	if !b.Tracked(id) || !b.IsExited(id) {
		t.Fatal("P2-1: Prune removed unrelated server entry")
	}

	// Confirmed unloaded on a ready server (stillLoaded=false, serverReady=true) cleans up id.
	due = b.PlanRelease(now.Add(time.Second), func(string, string, string) codexdaemon.ReleaseTarget {
		return codexdaemon.NewReleaseTarget(false, "srv1", "", true, true, false)
	})
	if len(due) != 0 || b.Tracked(id) || b.IsExited(id) {
		t.Fatalf("confirmed unloaded thread was not cleaned up: due=%v tracked=%v exited=%v", due, b.Tracked(id), b.IsExited(id))
	}
}

func TestExitBookRapidInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		b := codexdaemon.NewExitBook()
		grace := 5 * time.Second
		b.SetTiming(grace, time.Second, 10*time.Second, 30*time.Second)
		now := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
		const id = "01900000-0000-7000-8000-000000000099"
		gens := []string{"gen1", "gen2"}

		var (
			live         bool
			seen         bool
			missingSince time.Time
			exited       bool
			busy         bool
			releasedGen  string
			fences       []uint64
		)

		steps := rapid.IntRange(15, 60).Draw(rt, "steps")
		for range steps {
			op := rapid.IntRange(0, 7).Draw(rt, "op")
			now = now.Add(time.Duration(rapid.IntRange(0, 6).Draw(rt, "dt")) * time.Second)
			switch op {
			case 0: // Observe live
				b.Observe(map[string]codexdaemon.LiveThread{id: codexdaemon.NewLiveThread("srv1", "/h1")}, now, nil)
				seen, live, exited, missingSince, releasedGen = true, true, false, time.Time{}, ""
				if b.IsExited(id) {
					rt.Fatalf("live thread reported exited")
				}
			case 1: // Observe absent
				got := b.Observe(nil, now, nil)
				wasExited := exited
				if seen && live {
					live = false
					missingSince = now
				}
				if seen && !live && !exited && !missingSince.IsZero() && now.Sub(missingSince) >= grace {
					exited = true
				}
				if exited != b.IsExited(id) {
					rt.Fatalf("exited mismatch: model=%v got=%v", exited, b.IsExited(id))
				}
				if !wasExited && exited {
					if len(got) != 1 || got[0] != id {
						rt.Fatalf("expected newlyExited=[%s], got %v", id, got)
					}
					for _, ep := range fences {
						if b.CanRememberJoin(id, ep) {
							rt.Fatalf("old fence epoch %d still allowed remember after exit", ep)
						}
					}
					fences = nil
				}
			case 2: // Capture JoinFence while live
				ex, ep := b.JoinFence(id)
				if ex != exited {
					rt.Fatalf("JoinFence exited=%v, model=%v", ex, exited)
				}
				if !ex && seen {
					fences = append(fences, ep)
				}
			case 3: // PlanRelease with reconnect or stillLoaded -> must NEVER drop exited tracking
				stillLoaded := rapid.Bool().Draw(rt, "stillLoaded")
				serverReady := rapid.Bool().Draw(rt, "serverReady")
				if !stillLoaded && serverReady {
					stillLoaded = true
				}
				b.PlanRelease(now, func(string, string, string) codexdaemon.ReleaseTarget {
					return codexdaemon.NewReleaseTarget(false, "srv1", "", false, serverReady, stillLoaded)
				})
				if exited && !b.Tracked(id) {
					rt.Fatalf("PlanRelease dropped exited thread when serverReady=%v stillLoaded=%v", serverReady, stillLoaded)
				}
				if !serverReady {
					releasedGen = ""
				}
			case 4: // StartRelease on gen
				gen := gens[rapid.IntRange(0, len(gens)-1).Draw(rt, "gen")]
				started := b.StartRelease(id, gen, now)
				if started {
					if !exited || live || busy || releasedGen == gen {
						rt.Fatalf("StartRelease violated guard: exited=%v live=%v busy=%v releasedGen=%q gen=%q",
							exited, live, busy, releasedGen, gen)
					}
					busy = true
				}
			case 5: // EndRelease
				if busy {
					gen := gens[rapid.IntRange(0, len(gens)-1).Draw(rt, "endGen")]
					failed := rapid.Bool().Draw(rt, "failed")
					var err error
					if failed {
						err = context.DeadlineExceeded
					}
					b.EndRelease(id, gen, err, now)
					busy = false
					if exited && !live && !failed {
						releasedGen = gen
					}
				}
			case 6: // NoteTransientJoin
				b.NoteTransientJoin(id)
				if exited && !live {
					releasedGen = ""
				}
			case 7: // NoteUnloaded
				b.NoteUnloaded(id)
				if exited && !live && !busy {
					seen, exited, missingSince, releasedGen = false, false, time.Time{}, ""
				}
				if busy && exited && !b.Tracked(id) {
					rt.Fatalf("NoteUnloaded deleted busy entry")
				}
			}
		}
	})
}
