package codexdaemon_test

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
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

	// While busy (turn running), PlanRelease defers unsubscribe.
	due := b.PlanRelease(now, func(string, string, string) codexdaemon.ReleaseTarget {
		return codexdaemon.NewReleaseTarget(true, "srv1", "gen1", false, true)
	})
	if len(due) != 0 {
		t.Fatalf("busy thread scheduled for release: %v", due)
	}

	// Once idle, PlanRelease schedules unsubscribe.
	due = b.PlanRelease(now, func(string, string, string) codexdaemon.ReleaseTarget {
		return codexdaemon.NewReleaseTarget(true, "srv1", "gen1", true, true)
	})
	if len(due) != 1 || due[0] != id {
		t.Fatalf("idle exited thread not scheduled: %v", due)
	}

	// Simulate timeout/unanswered unsubscribe: retains exited state and backs off.
	if !b.StartRelease(id, now) {
		t.Fatal("StartRelease failed")
	}
	b.EndRelease(id, "gen1", context.DeadlineExceeded, now)
	if !b.IsExited(id) {
		t.Fatal("failed unsubscribe cleared exited mark")
	}
	due = b.PlanRelease(now.Add(time.Second), func(string, string, string) codexdaemon.ReleaseTarget {
		return codexdaemon.NewReleaseTarget(true, "srv1", "gen1", true, true)
	})
	if len(due) != 0 {
		t.Fatalf("retried immediately during backoff: %v", due)
	}

	// After backoff elapses, retry succeeds and marks gen1 released.
	now = now.Add(20 * time.Second)
	due = b.PlanRelease(now, func(string, string, string) codexdaemon.ReleaseTarget {
		return codexdaemon.NewReleaseTarget(true, "srv1", "gen1", true, true)
	})
	if len(due) != 1 || due[0] != id {
		t.Fatalf("did not retry after backoff: %v", due)
	}
	if !b.StartRelease(id, now) {
		t.Fatal("StartRelease after backoff failed")
	}
	b.EndRelease(id, "gen1", nil, now)

	// Same generation, still loaded and idle: must not spam unsubscribe.
	due = b.PlanRelease(now.Add(time.Second), func(string, string, string) codexdaemon.ReleaseTarget {
		return codexdaemon.NewReleaseTarget(true, "srv1", "gen1", true, true)
	})
	if len(due) != 0 {
		t.Fatalf("spammed unsubscribe on already released generation: %v", due)
	}

	// Phone sends a message later -> transient join clears releasedGen -> once idle, releases again.
	b.NoteTransientJoin(id)
	due = b.PlanRelease(now.Add(2*time.Second), func(string, string, string) codexdaemon.ReleaseTarget {
		return codexdaemon.NewReleaseTarget(true, "srv1", "gen1", true, true)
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

func TestExitBookRetainsTrackingAcrossReconnectDuringGraceExpiry(t *testing.T) {
	b := codexdaemon.NewExitBook()
	now := time.Date(2026, 12, 31, 11, 0, 0, 0, time.UTC)
	b.SetTiming(5*time.Second, 2*time.Second, 10*time.Second, 60*time.Second)

	const id = "01900000-0000-7000-8000-000000000020"
	b.Observe(map[string]codexdaemon.LiveThread{id: codexdaemon.NewLiveThread("srv1", "/codex")}, now, nil)

	// Pane exits.
	now = now.Add(time.Second)
	b.Observe(nil, now, nil)

	// Grace expires while srv1 is reconnecting (hasOwner=false, serverReady=false).
	now = now.Add(5 * time.Second)
	exited := b.Observe(nil, now, nil)
	if len(exited) != 1 || exited[0] != id {
		t.Fatalf("expected newlyExited=[%s], got %v", id, exited)
	}
	due := b.PlanRelease(now, func(_, sid, _ string) codexdaemon.ReleaseTarget {
		if sid != "srv1" {
			t.Errorf("lost remembered serverID: got %q", sid)
		}
		return codexdaemon.NewReleaseTarget(false, sid, "", true, false)
	})
	if len(due) != 0 {
		t.Fatalf("scheduled release while server disconnected: %v", due)
	}
	if !b.IsExited(id) || !b.Tracked(id) {
		t.Fatal("CRITICAL: exit tracking dropped while app-server was reconnecting during grace expiry")
	}

	// Server reconnects as gen2 with thread still loaded and idle -> MUST schedule unsubscribe!
	now = now.Add(2 * time.Second)
	due = b.PlanRelease(now, func(string, string, string) codexdaemon.ReleaseTarget {
		return codexdaemon.NewReleaseTarget(true, "srv1", "gen2", true, true)
	})
	if len(due) != 1 || due[0] != id {
		t.Fatalf("after reconnect with loaded thread, expected unsubscribe due=[%s], got %v", id, due)
	}

	// If server reconnects and thread is already unloaded (hasOwner=false, serverReady=true), clean up.
	due = b.PlanRelease(now.Add(time.Second), func(string, string, string) codexdaemon.ReleaseTarget {
		return codexdaemon.NewReleaseTarget(false, "srv1", "", true, true)
	})
	if len(due) != 0 || b.Tracked(id) || b.IsExited(id) {
		t.Fatalf("confirmed unloaded thread was not cleaned up: due=%v tracked=%v exited=%v", due, b.Tracked(id), b.IsExited(id))
	}
}
