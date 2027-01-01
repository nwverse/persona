package knowledge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"pgregory.net/rapid"
)

type indexStarvationLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *indexStarvationLog) logf(format string, args ...any) {
	l.mu.Lock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
	l.mu.Unlock()
}

func (l *indexStarvationLog) count(sub string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, line := range l.lines {
		if strings.Contains(line, sub) {
			n++
		}
	}
	return n
}

func indexStarvationFixture(t *testing.T) (*Component, *kb.Engine, *indexStarvationLog) {
	t.Helper()
	log := &indexStarvationLog{}
	c := kbServiceOn(t, newFakeHub(), nil, t.TempDir(), log.logf)
	c.kbPressure.sample = func() kbResourceSample { return kbResourceSample{} }
	c.heavyDisk.getenv = func(string) string { return "" }
	return c, kbEng(t, c), log
}

func TestKBIndexLaneAntiStarvationUnderSustainedHostPressure(t *testing.T) {
	c, e, log := indexStarvationFixture(t)
	var clockMu sync.Mutex
	now := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}
	c.heavyDisk.now = getNow
	c.kbPressure.now = getNow
	// Sustained ambient host load above 1.5*cores (e.g., busy devbox), no foreground DB pool contention.
	c.kbPressure.sample = func() kbResourceSample {
		return kbResourceSample{load1: 24, cores: 8, ioSome10: 65}
	}

	// Put one settled file in the archive so the index actually reads and publishes.
	doc := filepath.Join(e.Store.Dir, kb.KindDoc, "note.md")
	if err := os.MkdirAll(filepath.Dir(doc), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(doc, []byte("anti-starvation needle\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(doc, old, old); err != nil {
		t.Fatal(err)
	}

	r := &kbIndexRuns{}
	if c.kbIndexLane(context.Background(), e, r) {
		t.Fatal("first index attempt ran immediately despite ambient host pressure")
	}
	if !r.last.IsZero() || r.failed != 0 || r.wait != 0 {
		t.Fatalf("pressure deferral mutated failure bookkeeping: %+v", r)
	}
	if n := log.count("step=search_index action=yield reason=host_pressure"); n != 1 {
		t.Fatalf("host pressure yield log lines = %d, want 1", n)
	}

	// Still under the cap: must remain deferred.
	advance(kbHeavyDiskPressureMax - time.Second)
	if c.kbIndexLane(context.Background(), e, r) {
		t.Fatal("index ran under sustained host pressure before kbHeavyDiskPressureMax")
	}

	// Cross the anti-starvation cap: must run to completion even though waitForKBBackground
	// sees the same sustained host pressure during the update.
	advance(2 * time.Second)
	if !c.kbIndexLane(context.Background(), e, r) {
		t.Fatal("index remained starved after kbHeavyDiskPressureMax of sustained host pressure")
	}
	if !e.Store.SearchIndexReady() {
		t.Fatal("index did not complete after anti-starvation admission")
	}
	if !r.last.Equal(getNow()) || r.failed != 0 {
		t.Fatalf("unexpected index bookkeeping after anti-starvation run: %+v", r)
	}

	// After the run succeeds, a subsequent ordinary cycle under continued host pressure
	// respects policy.indexEvery (kbIndexEveryBusy = 15m) before starting a fresh kbHeavyDiskPressureMax deferral window.
	advance(kbIndexEvery)
	if c.kbIndexLane(context.Background(), e, r) {
		t.Fatal("periodic index run started before policy.indexEvery (kbIndexEveryBusy)")
	}
	// Even after kbHeavyDiskPressureMax past that early check, it must only count from when policy.indexEvery elapsed.
	advance(kbIndexEveryBusy - kbIndexEvery)
	if c.kbIndexLane(context.Background(), e, r) {
		t.Fatal("periodic index run bypassed fresh host pressure window after policy.indexEvery")
	}
	advance(kbHeavyDiskPressureMax - time.Second)
	if c.kbIndexLane(context.Background(), e, r) {
		t.Fatal("periodic index run ran before kbHeavyDiskPressureMax elapsed after policy.indexEvery")
	}
	advance(2 * time.Second)
	if !c.kbIndexLane(context.Background(), e, r) {
		t.Fatal("subsequent index run starved past a second kbHeavyDiskPressureMax window")
	}
}

func TestKBIndexLaneResetsStaleHostPressureAfterQuietForegroundGap(t *testing.T) {
	c, e, _ := indexStarvationFixture(t)
	now := time.Date(2027, 1, 2, 0, 30, 0, 0, time.UTC)
	c.heavyDisk.now = func() time.Time { return now }
	c.kbPressure.now = func() time.Time { return now }
	sample := kbResourceSample{load1: 24, cores: 8}
	c.kbPressure.sample = func() kbResourceSample { return sample }

	r := &kbIndexRuns{}
	// Start a host-pressure deferral streak at t0.
	if c.kbIndexLane(context.Background(), e, r) {
		t.Fatal("expected initial host-pressure deferral")
	}
	// Host pressure subsides while foreground interaction keeps deferring the lane.
	sample = kbResourceSample{}
	now = now.Add(kbPressureHold + time.Minute)
	c.kbPressure.noteInteraction(now)
	if c.kbIndexLane(context.Background(), e, r) {
		t.Fatal("expected foreground deferral")
	}
	// Much later (> kbHeavyDiskPressureMax after t0), foreground quiets down and a brief host spike occurs.
	// The stale t0 timestamp must have been cleared, so the transient spike defers normally instead of overriding immediately.
	now = now.Add(kbHeavyDiskPressureMax + kbForegroundQuiet + time.Minute)
	sample = kbResourceSample{load1: 24, cores: 8}
	if c.kbIndexLane(context.Background(), e, r) {
		t.Fatal("stale host-pressure timestamp survived quiet interval and granted immediate override")
	}
}

func TestKBIndexLaneStillYieldsToForegroundSignalsPastHostPressureCap(t *testing.T) {
	t.Run("foreground_db_pool_saturation", func(t *testing.T) {
		c, e, _ := indexStarvationFixture(t)
		now := time.Date(2027, 1, 2, 1, 0, 0, 0, time.UTC)
		c.heavyDisk.now = func() time.Time { return now }
		c.kbPressure.now = func() time.Time { return now }
		c.kbPressure.sample = func() kbResourceSample {
			return kbResourceSample{fgWaiting: 2, fgAcquired: 8, fgMax: 8, load1: 24, cores: 8}
		}
		r := &kbIndexRuns{}
		for range 3 {
			if c.kbIndexLane(context.Background(), e, r) {
				t.Fatal("index ran while foreground DB pool had waiters")
			}
			now = now.Add(kbHeavyDiskPressureMax)
		}
		// Saturation without waiter (fgAcquired >= fgMax) must also keep yielding.
		c.kbPressure.sample = func() kbResourceSample {
			return kbResourceSample{fgAcquired: 8, fgMax: 8, load1: 24, cores: 8}
		}
		now = now.Add(kbPressureSampleEvery)
		if c.kbIndexLane(context.Background(), e, r) {
			t.Fatal("index ran while foreground DB pool was saturated")
		}
	})

	t.Run("recent_foreground_interaction", func(t *testing.T) {
		c, e, _ := indexStarvationFixture(t)
		now := time.Date(2027, 1, 2, 2, 0, 0, 0, time.UTC)
		c.heavyDisk.now = func() time.Time { return now }
		c.kbPressure.now = func() time.Time { return now }
		c.kbPressure.sample = func() kbResourceSample { return kbResourceSample{ioFull10: 90} }
		r := &kbIndexRuns{}
		// First defer to host pressure, then cross the cap.
		if c.kbIndexLane(context.Background(), e, r) {
			t.Fatal("expected initial host-pressure deferral")
		}
		now = now.Add(kbHeavyDiskPressureMax + time.Second)
		// A foreground read arrives just before admission: must still yield.
		c.kbPressure.noteInteraction(now)
		if c.kbIndexLane(context.Background(), e, r) {
			t.Fatal("index bypassed recent foreground read after host pressure cap")
		}
	})

	t.Run("active_foreground_search", func(t *testing.T) {
		c, e, _ := indexStarvationFixture(t)
		now := time.Date(2027, 1, 2, 3, 0, 0, 0, time.UTC)
		c.heavyDisk.now = func() time.Time { return now }
		c.kbPressure.now = func() time.Time { return now }
		c.kbPressure.sample = func() kbResourceSample { return kbResourceSample{load1: 30, cores: 8} }
		// Put a doc in place and block inside skipPath so e.SearchActive() is true.
		doc := filepath.Join(e.Store.Dir, kb.KindDoc, "block.md")
		if err := os.MkdirAll(filepath.Dir(doc), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(doc, []byte("active search target\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		r := &kbIndexRuns{}
		if c.kbIndexLane(context.Background(), e, r) {
			t.Fatal("expected initial host-pressure deferral")
		}
		now = now.Add(kbHeavyDiskPressureMax + time.Second)

		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = e.SearchTieredResultsContext(t.Context(), "active search target", "", false, 5, func(string) bool {
				once.Do(func() { close(entered) })
				<-release
				return false
			})
		}()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("foreground search did not enter")
		}
		if !e.SearchActive() {
			close(release)
			<-done
			t.Fatal("expected SearchActive() to be true while search is blocked")
		}
		if c.kbIndexLane(context.Background(), e, r) {
			close(release)
			<-done
			t.Fatal("index started while a foreground search was active")
		}
		close(release)
		<-done
	})
}

func TestWaitForKBBackgroundBoundedHostPressureAndStrictPurgeFence(t *testing.T) {
	t.Run("bounded_ambient_host_pressure", func(t *testing.T) {
		c, e, _ := indexStarvationFixture(t)
		var clockMu sync.Mutex
		now := time.Date(2027, 1, 2, 4, 0, 0, 0, time.UTC)
		clockReads := 0
		secondRead := make(chan struct{})
		c.kbPressure.now = func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			clockReads++
			if clockReads == 2 {
				close(secondRead)
			}
			return now
		}
		c.kbPressure.sample = func() kbResourceSample {
			return kbResourceSample{load1: 20, cores: 4}
		}
		done := make(chan error, 1)
		go func() {
			done <- c.waitForKBBackground(t.Context(), e)
		}()
		select {
		case <-secondRead:
		case <-time.After(3 * time.Second):
			t.Fatal("waitForKBBackground did not record initial hostWaitSince")
		}
		select {
		case err := <-done:
			t.Fatalf("waitForKBBackground returned before cap: %v", err)
		case <-time.After(40 * time.Millisecond):
		}

		// Advance synthetic clock past kbHeavyDiskPressureMax: wait must unblock cleanly.
		clockMu.Lock()
		now = now.Add(kbHeavyDiskPressureMax + time.Second)
		clockMu.Unlock()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("waitForKBBackground returned error after host pressure cap: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("waitForKBBackground remained blocked past kbHeavyDiskPressureMax under ambient host pressure")
		}
	})

	t.Run("override_still_yields_to_fg_pool_and_purge", func(t *testing.T) {
		st := newKBStore()
		c := kbServiceOn(t, newFakeHub(), st, t.TempDir(), nil)
		e := kbEng(t, c)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		work, err := memorypurge.CaptureWork(ctx, st)
		if err != nil {
			t.Fatal(err)
		}
		entered := make(chan struct{})
		var once sync.Once
		c.kbPressure.sample = func() kbResourceSample {
			once.Do(func() { close(entered) })
			return kbResourceSample{fgWaiting: 1, load1: 24, cores: 8}
		}
		done := make(chan error, 1)
		go func() { done <- c.waitForKBBackground(withKBIndexHostPressureState(work, true), e) }()
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal("override run did not yield to foreground DB pool saturation")
		}
		if _, err := memorypurge.Accept(ctx, st, "purge-override", assistantwire.PurgeSelector{Source: "erase"}, nil); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if !errors.Is(err, memorypurge.ErrRevoked) {
				t.Fatalf("purge did not revoke override background wait: %v", err)
			}
		case <-ctx.Done():
			t.Fatal("purge remained blocked during override wait")
		}
	})

	t.Run("per_run_budget_prevents_repeated_30m_stalls_across_yield_points", func(t *testing.T) {
		c, e, _ := indexStarvationFixture(t)
		var clockMu sync.Mutex
		now := time.Date(2027, 1, 2, 4, 30, 0, 0, time.UTC)
		clockReads := 0
		secondRead := make(chan struct{})
		c.kbPressure.now = func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			clockReads++
			if clockReads == 2 {
				close(secondRead)
			}
			return now
		}
		c.kbPressure.sample = func() kbResourceSample { return kbResourceSample{load1: 24, cores: 8} }

		// Simulate a run that started during a quiet window (override=false) and then hit sustained host pressure.
		runCtx := withKBIndexHostPressureState(t.Context(), false)
		firstDone := make(chan error, 1)
		go func() { firstDone <- c.waitForKBBackground(runCtx, e) }()
		// Wait until waitForKBBackground has called both kbPolicy (clock read #1) and shouldYieldKBBackground
		// (clock read #2, which initializes hostWaitSince) before advancing the synthetic clock.
		select {
		case <-secondRead:
		case <-time.After(3 * time.Second):
			t.Fatal("first yield point did not record initial hostWaitSince")
		}
		clockMu.Lock()
		now = now.Add(kbHeavyDiskPressureMax + time.Second)
		clockMu.Unlock()
		select {
		case err := <-firstDone:
			if err != nil {
				t.Fatalf("first yield point failed: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("first yield point did not unblock at per-run cap")
		}
		// Subsequent yield points in the same run must return immediately without another 30m wait.
		start := time.Now()
		if err := c.waitForKBBackground(runCtx, e); err != nil {
			t.Fatalf("second yield point failed: %v", err)
		}
		if took := time.Since(start); took > time.Second {
			t.Fatalf("second yield point in the same run stalled for %s instead of reusing per-run override", took)
		}
	})
}

func TestKBBackgroundYieldStateMachineProperty(t *testing.T) {
	store, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &kb.Engine{Store: store}
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Date(2027, 1, 2, 5, 0, 0, 0, time.UTC)
		c := &Component{}
		c.kbPressure.now = func() time.Time { return now }
		c.heavyDisk.now = func() time.Time { return now }

		initialOverride := rapid.Bool().Draw(rt, "initialOverride")
		runCtx := withKBIndexHostPressureState(context.Background(), initialOverride)
		st := kbIndexHostPressureStateFrom(runCtx)
		var hostWaitSince time.Time
		expectedWaited := time.Duration(0)
		expectedOverride := initialOverride

		steps := rapid.IntRange(4, 24).Draw(rt, "steps")
		for step := range steps {
			dt := time.Duration(rapid.Int64Range(1, int64(20*time.Minute/time.Second)).Draw(rt, "dtSec")) * time.Second
			now = now.Add(dt)

			interact := rapid.Bool().Draw(rt, "interact")
			if interact {
				c.kbPressure.noteInteraction(now)
			}
			s := kbResourceSample{
				fgWaiting:  rapid.Int64Range(0, 2).Draw(rt, "fgWait"),
				fgAcquired: rapid.Int32Range(0, 8).Draw(rt, "fgAcq"),
				fgMax:      rapid.Int32Range(0, 8).Draw(rt, "fgMax"),
				ioFull10:   rapid.Float64Range(0, 30).Draw(rt, "ioFull"),
				load1:      rapid.Float64Range(0, 16).Draw(rt, "load1"),
				cores:      4,
			}
			p := c.kbPressure.observe(now, s)

			// Invariant 1: fgPressured implies pressured and yieldIndex.
			if p.foregroundPressured && (!p.pressured || !p.yieldIndex) {
				rt.Fatalf("step %d: fgPressured=true without pressured/yieldIndex: %+v", step, p)
			}

			// Track expected per-run ambient wait accumulation.
			prevWaitSince := hostWaitSince
			got := c.shouldYieldKBBackground(runCtx, e, p, &hostWaitSince)

			if p.interactive || p.foregroundPressured {
				if !got {
					rt.Fatalf("step %d: failed to yield on foreground signal (interactive=%v fgPressured=%v override=%v)", step, p.interactive, p.foregroundPressured, expectedOverride)
				}
				if !hostWaitSince.IsZero() {
					rt.Fatalf("step %d: foreground signal did not reset hostWaitSince", step)
				}
				continue
			}
			if !p.yieldIndex {
				if got {
					rt.Fatalf("step %d: yielded with yieldIndex=false", step)
				}
				if !hostWaitSince.IsZero() {
					rt.Fatalf("step %d: quiet sample did not reset hostWaitSince", step)
				}
				continue
			}
			// Pure ambient host pressure.
			if expectedOverride {
				if got {
					rt.Fatalf("step %d: yielded under ambient host pressure after override was set", step)
				}
				continue
			}
			if prevWaitSince.IsZero() {
				if !got || !hostWaitSince.Equal(now) {
					rt.Fatalf("step %d: first ambient yield did not initialize hostWaitSince (got=%v waitSince=%v)", step, got, hostWaitSince)
				}
				continue
			}
			expectedWaited += now.Sub(prevWaitSince)
			if expectedWaited >= kbHeavyDiskPressureMax {
				expectedOverride = true
			}
			if got == expectedOverride {
				rt.Fatalf("step %d: ambient yield=%v, expectedOverride=%v (expectedWaited=%s actualWaited=%s)", step, got, expectedOverride, expectedWaited, st.waited)
			}
		}
	})
}
