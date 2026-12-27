package agy

import (
	"io/fs"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agyinput"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type fakeLogFileInfo struct {
	name string
	size int64
	mod  time.Time
}

func (f fakeLogFileInfo) Name() string       { return f.name }
func (f fakeLogFileInfo) Size() int64        { return f.size }
func (f fakeLogFileInfo) Mode() fs.FileMode  { return 0o600 }
func (f fakeLogFileInfo) ModTime() time.Time { return f.mod }
func (f fakeLogFileInfo) IsDir() bool        { return false }
func (f fakeLogFileInfo) Sys() any           { return nil }

func TestInputStoreNilGuards(t *testing.T) {
	var s *inputStore
	now := time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)
	info := fakeLogFileInfo{name: "task.log", size: 12, mod: now}

	if got := s.messages("conv-1", t.TempDir(), now); len(got.Ended) != 0 || !got.Restart.IsZero() {
		t.Fatalf("nil messages = %+v, want empty", got)
	}
	if s.quietFor("p", info, now) {
		t.Fatal("nil quietFor = true, want false")
	}
	if s.isOver("p", info, now) {
		t.Fatal("nil isOver = true, want false")
	}
	s.markOver("p", info, now)
	if _, ok := s.scan("pane-1", now); ok {
		t.Fatal("nil scan = ok, want false")
	}
	s.setScan("pane-1", agyinput.NewPaneScan(now))
	if got := s.cardTask("card-1"); got != "" {
		t.Fatalf("nil cardTask = %q, want empty", got)
	}
	if _, ok := s.started("pane-1", now); ok {
		t.Fatal("nil started = ok, want false")
	}
	s.setStarted("pane-1", now, now)
	if _, ok := s.card("card-1", now); ok {
		t.Fatal("nil card = ok, want false")
	}
	s.keepCard("card-1", proto.Interaction{ID: "card-1"}, now)
	s.prune(now)

	var nonNil inputStore
	if nonNil.quietFor("p", nil, now) {
		t.Fatal("nil FileInfo quietFor = true, want false")
	}
	if nonNil.isOver("p", nil, now) {
		t.Fatal("nil FileInfo isOver = true, want false")
	}
	nonNil.markOver("p", nil, now)
}

func TestInputStoreBackwardClockHandling(t *testing.T) {
	t0 := time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)
	info := fakeLogFileInfo{name: "task.log", size: 42, mod: t0}

	t.Run("quietFor_resets_since_on_backward_clock_without_dropping_over", func(t *testing.T) {
		var s inputStore
		if s.quietFor("log-1", info, t0) {
			t.Fatal("initial quietFor should be false")
		}
		s.markOver("log-1", info, t0)

		// Clock steps backward by 10 minutes; quietFor resets its baseline to backNow
		// so subsequent Quiet duration reaches quiet instead of stalling for 10 minutes.
		backNow := t0.Add(-10 * time.Minute)
		if s.quietFor("log-1", info, backNow) {
			t.Fatal("quietFor immediately after backward clock should be false")
		}
		if !s.isOver("log-1", info, backNow) {
			t.Fatal("backward clock reset in quietFor must preserve over marker")
		}
		if !s.quietFor("log-1", info, backNow.Add(agyinput.Quiet)) {
			t.Fatal("quietFor must become true once agyinput.Quiet elapses after backward clock jump")
		}
	})

	t.Run("scan_and_started_expire_on_backward_clock", func(t *testing.T) {
		var s inputStore
		s.setScan("pane-1", agyinput.NewPaneScan(t0))
		s.setStarted("pane-1", t0.Add(-time.Minute), t0)

		if _, ok := s.scan("pane-1", t0.Add(-time.Second)); ok {
			t.Fatal("scan must not return a cached entry when clock steps backward")
		}
		if _, ok := s.started("pane-1", t0.Add(-time.Second)); ok {
			t.Fatal("started must not return a cached entry when clock steps backward")
		}
	})

	t.Run("prune_evicts_all_maps_on_backward_clock", func(t *testing.T) {
		var s inputStore
		s.quietFor("log-1", info, t0)
		s.messages("conv-1", t.TempDir(), t0)
		s.setStarted("pane-1", t0, t0)
		s.setScan("pane-1", agyinput.NewPaneScan(t0))
		s.keepCard("card-1", proto.Interaction{ID: "card-1"}, t0)

		s.prune(t0.Add(-time.Second))

		if len(s.logs) != 0 || len(s.convs) != 0 || len(s.starts) != 0 || len(s.scans) != 0 || len(s.cards) != 0 {
			t.Fatalf("prune on backward clock left entries: logs=%d convs=%d starts=%d scans=%d cards=%d",
				len(s.logs), len(s.convs), len(s.starts), len(s.scans), len(s.cards))
		}
	})
}

func TestRapidInputStoreClockWindows(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var s inputStore
		t0 := time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)
		info := fakeLogFileInfo{name: "task.log", size: 100, mod: t0}

		s.setScan("p", agyinput.NewPaneScan(t0))
		s.setStarted("p", t0.Add(-time.Minute), t0)
		s.quietFor("l", info, t0)
		s.keepCard("c", proto.Interaction{ID: "c"}, t0)

		deltaSec := rapid.IntRange(-600, 600).Draw(rt, "deltaSec")
		t1 := t0.Add(time.Duration(deltaSec) * time.Second)
		elapsed := t1.Sub(t0)

		_, scanOK := s.scan("p", t1)
		wantScan := elapsed >= 0 && elapsed < agyinput.ScanKeep
		if scanOK != wantScan {
			rt.Fatalf("scan(delta=%v) = %v, want %v", elapsed, scanOK, wantScan)
		}

		_, startedOK := s.started("p", t1)
		wantStarted := elapsed >= 0 && elapsed < agyinput.StartKeep
		if startedOK != wantStarted {
			rt.Fatalf("started(delta=%v) = %v, want %v", elapsed, startedOK, wantStarted)
		}

		quiet1 := s.quietFor("l", info, t1)
		wantQuiet1 := elapsed >= agyinput.Quiet
		if quiet1 != wantQuiet1 {
			rt.Fatalf("quietFor(delta=%v) = %v, want %v", elapsed, quiet1, wantQuiet1)
		}
		if elapsed < 0 {
			// After a backward jump resets l.since to t1, waiting agyinput.Quiet must succeed.
			if !s.quietFor("l", info, t1.Add(agyinput.Quiet)) {
				rt.Fatalf("quietFor stalled after backward jump t1=%v", t1)
			}
		}

		s.prune(t1)
		// "c" and "p" were last seen at t0; prune uses keep=1m.
		wantPruned := elapsed < 0 || elapsed > time.Minute
		_, hasCard := s.cards["c"]
		_, hasScan := s.scans["p"]
		_, hasStart := s.starts["p"]
		if hasCard == wantPruned || hasScan == wantPruned || hasStart == wantPruned {
			rt.Fatalf("prune(delta=%v): hasCard=%v hasScan=%v hasStart=%v wantPruned=%v",
				elapsed, hasCard, hasScan, hasStart, wantPruned)
		}
	})
}

func TestInputStoreMergeMessageNotesReattachesAfterPrune(t *testing.T) {
	var s inputStore
	t0 := time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)
	orphan := &inputConvSeen{read: map[string]bool{}, ended: map[string]bool{}, seen: t0}
	s.convs = map[string]*inputConvSeen{"conv-1": orphan}

	// Simulate prune evicting conv-1 while disk I/O ran unlocked.
	s.prune(t0.Add(2 * time.Minute))
	if _, ok := s.convs["conv-1"]; ok {
		t.Fatal("expected prune to evict conv-1")
	}

	restartAt := t0.Add(30 * time.Second)
	s.mu.Lock()
	got := s.mergeMessageNotesLocked("conv-1", orphan, map[string]inputorchMessageNote{
		"m1.json": {Task: "task-1", Restart: restartAt},
	}, t0.Add(2*time.Minute+time.Second))
	s.mu.Unlock()

	if !got.Ended["task-1"] || !got.Restart.Equal(restartAt) {
		t.Fatalf("merged conv = %+v, want task-1 ended and restart=%v", got, restartAt)
	}
	if cur := s.convs["conv-1"]; cur == nil || !cur.read["m1.json"] || !cur.ended["task-1"] {
		t.Fatalf("expected conv-1 reattached with read/ended notes, got %+v", cur)
	}
}
