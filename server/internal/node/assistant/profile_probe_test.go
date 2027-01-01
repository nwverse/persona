package assistant

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
)

func TestProfileProbeCacheHitMissSingleflightAndExpiry(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	cache := NewProfileProbeCacheWithClock(clock)
	var runs atomic.Int32

	// Failed probe is never cached.
	_, err := cache.Get(context.Background(), "/home/u", "work", nil, "s1", true, func(context.Context) (any, bool, error) {
		runs.Add(1)
		return nil, true, errors.New("boom")
	})
	if err == nil || runs.Load() != 1 {
		t.Fatalf("failed probe: err=%v runs=%d", err, runs.Load())
	}

	// Unaccepted probe (fingerprint mismatch) is returned but not cached.
	val, err := cache.Get(context.Background(), "/home/u", "work", nil, "s1", true, func(context.Context) (any, bool, error) {
		runs.Add(1)
		return "unaccepted", false, nil
	})
	if err != nil || val != "unaccepted" || runs.Load() != 2 {
		t.Fatalf("unaccepted probe: val=%v err=%v runs=%d", val, err, runs.Load())
	}

	// Accepted probe is cached and reused while fresh and settled.
	val, err = cache.Get(context.Background(), "/home/u", "work", nil, "s1", true, func(context.Context) (any, bool, error) {
		runs.Add(1)
		return "p1", true, nil
	})
	if err != nil || val != "p1" || runs.Load() != 3 {
		t.Fatalf("first accepted probe: val=%v err=%v runs=%d", val, err, runs.Load())
	}
	val, err = cache.Get(context.Background(), "/home/u", "work", nil, "s1", true, func(context.Context) (any, bool, error) {
		runs.Add(1)
		return "should-not-run", true, nil
	})
	if err != nil || val != "p1" || runs.Load() != 3 {
		t.Fatalf("cached probe missed: val=%v err=%v runs=%d", val, err, runs.Load())
	}

	// Unsettled stamp forces a fresh probe even with same stamp.
	val, err = cache.Get(context.Background(), "/home/u", "work", nil, "s1", false, func(context.Context) (any, bool, error) {
		runs.Add(1)
		return "p2", true, nil
	})
	if err != nil || val != "p2" || runs.Load() != 4 {
		t.Fatalf("unsettled probe did not re-probe: val=%v err=%v runs=%d", val, err, runs.Load())
	}

	// Changed stamp invalidates immediately.
	val, err = cache.Get(context.Background(), "/home/u", "work", nil, "s2", true, func(context.Context) (any, bool, error) {
		runs.Add(1)
		return "p3", true, nil
	})
	if err != nil || val != "p3" || runs.Load() != 5 {
		t.Fatalf("stamp change did not invalidate: val=%v err=%v runs=%d", val, err, runs.Load())
	}

	// Aging past ProfileProbeFresh invalidates.
	advance(ProfileProbeFresh)
	val, err = cache.Get(context.Background(), "/home/u", "work", nil, "s2", true, func(context.Context) (any, bool, error) {
		runs.Add(1)
		return "p4", true, nil
	})
	if err != nil || val != "p4" || runs.Load() != 6 {
		t.Fatalf("expired probe was reused: val=%v err=%v runs=%d", val, err, runs.Load())
	}
}

func TestProfileProbeCacheSingleflightSurvivesCallerCancel(t *testing.T) {
	cache := NewProfileProbeCache()
	started := make(chan struct{})
	release := make(chan struct{})
	var runs atomic.Int32

	take := func(ctx context.Context) (any, bool, error) {
		if ctx.Err() != nil {
			t.Errorf("shared probe context must not be cancelled with first caller: %v", ctx.Err())
		}
		if runs.Add(1) == 1 {
			close(started)
			<-release
		}
		return "shared", true, nil
	}

	cctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := cache.Get(cctx, "/home/u", "slow", nil, "st", true, take)
		errCh <- err
	}()
	<-started
	cancel()
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled caller err = %v, want context.Canceled", err)
	}

	// Concurrent waiters share the same in-flight probe once released.
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, err := cache.Get(context.Background(), "/home/u", "slow", nil, "st", true, take)
			if err != nil || v != "shared" {
				t.Errorf("waiter got (%v, %v), want (shared, nil)", v, err)
			}
		}()
	}
	close(release)
	wg.Wait()
	if runs.Load() != 1 {
		t.Fatalf("runs = %d, want 1 shared probe", runs.Load())
	}
}

func TestProfileProbeCacheRenewPreservesUsedAndRespectsIdleCap(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	cache := NewProfileProbeCacheWithClock(clock)

	_, err := cache.Get(context.Background(), "/home/a", "work", []string{"--model", "opus"}, "s1", true, func(context.Context) (any, bool, error) {
		return "v1", true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = cache.Get(context.Background(), "/home/b", "other", nil, "s1", true, func(context.Context) (any, bool, error) {
		return "other", true, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Fresh probe is not due.
	if got := cache.Renew(context.Background(), "/home/a", func(string) (string, bool) { return "s1", true }, func(context.Context, string, []string) (any, bool, error) {
		return "v2", true, nil
	}); got != 0 {
		t.Fatalf("fresh probe renewed %d times, want 0", got)
	}

	// Advance into the renewal window.
	key := ProfileProbeKey("/home/a", "work", []string{"--model", "opus"})
	_, origUsed, ok := cache.EntryTimes(key)
	if !ok {
		t.Fatal("missing entry")
	}
	now = now.Add(ProfileProbeFresh - ProfileProbeRenew/2)

	// Unsettled stamp skips renewal.
	if got := cache.Renew(context.Background(), "/home/a", func(string) (string, bool) { return "s1", false }, func(context.Context, string, []string) (any, bool, error) {
		t.Fatal("must not renew unsettled stamp")
		return nil, false, nil
	}); got != 0 {
		t.Fatalf("unsettled renewed = %d, want 0", got)
	}

	// Settled stamp renews only /home/a and preserves original used timestamp.
	var renewedArgs []string
	if got := cache.Renew(context.Background(), "/home/a", func(string) (string, bool) { return "s1", true }, func(_ context.Context, _ string, args []string) (any, bool, error) {
		renewedArgs = args
		return "v2", true, nil
	}); got != 1 {
		t.Fatalf("renewed = %d, want 1", got)
	}
	if len(renewedArgs) != 2 || renewedArgs[0] != "--model" || renewedArgs[1] != "opus" {
		t.Fatalf("renewed args = %v", renewedArgs)
	}
	at, used, _ := cache.EntryTimes(key)
	if !at.Equal(now) || !used.Equal(origUsed) {
		t.Fatalf("after renewal at=%v used=%v, want at=%v used=%v", at, used, now, origUsed)
	}

	// Probe unused for >= ProfileProbeKeep is not renewed.
	cache.SetHomeTimes("/home/a", now.Add(-(ProfileProbeFresh - ProfileProbeRenew/2)), now.Add(-ProfileProbeKeep))
	if got := cache.Renew(context.Background(), "/home/a", func(string) (string, bool) { return "s1", true }, func(context.Context, string, []string) (any, bool, error) {
		t.Fatal("stale-unused probe must not renew")
		return nil, false, nil
	}); got != 0 {
		t.Fatalf("unused probe renewed = %d, want 0", got)
	}
}

func TestShellStampAtDetectsEditsSettlingAndFingerprints(t *testing.T) {
	home := t.TempDir()
	rc := filepath.Join(home, ".zshrc")
	script := filepath.Join(home, "wrapper")
	if err := os.WriteFile(rc, []byte("export A=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	old := now.Add(-time.Hour)
	_ = os.Chtimes(rc, old, old)
	_ = os.Chtimes(script, old, old)

	s1, settled1 := ShellStampAt(home, []string{"B=2", "A=1"}, "", []string{script}, func(string) string { return "fp1" }, func() time.Time { return now })
	s2, settled2 := ShellStampAt(home, []string{"A=1", "B=2"}, "", []string{script}, func(string) string { return "fp1" }, func() time.Time { return now })
	if !settled1 || !settled2 || s1 != s2 {
		t.Fatalf("order-independent settled stamps differed: (%q,%v) vs (%q,%v)", s1, settled1, s2, settled2)
	}

	// Script fingerprint change changes stamp.
	s3, settled3 := ShellStampAt(home, []string{"A=1", "B=2"}, "", []string{script}, func(string) string { return "fp2" }, func() time.Time { return now })
	if !settled3 || s3 == s1 {
		t.Fatalf("fingerprint change did not change stamp: (%q,%v)", s3, settled3)
	}

	// Recent file edit marks settled=false.
	recent := now.Add(-500 * time.Millisecond)
	_ = os.Chtimes(rc, recent, recent)
	_, settled4 := ShellStampAt(home, []string{"A=1", "B=2"}, "", []string{script}, func(string) string { return "fp1" }, func() time.Time { return now })
	if settled4 {
		t.Fatal("recent startup file edit must report settled=false")
	}
}

// A probe that fails still hands its callers the partial value it got with the error (a caller reads the shell
// environment from it), and the failure is not cached: the next caller takes the probe again.
func TestProfileProbeCacheReturnsThePartialValueWithItsError(t *testing.T) {
	cache := NewProfileProbeCacheWithClock(time.Now)
	runs := 0
	take := func(context.Context) (any, bool, error) {
		runs++
		return "partial shell", true, errors.New("launcher did not answer")
	}
	for i := range 2 {
		val, err := cache.Get(context.Background(), "/home/u", "work", nil, "s1", true, take)
		if err == nil || val != "partial shell" || runs != i+1 {
			t.Fatalf("get %d = (%v, %v) after %d runs, want the partial value with its error, taken again", i, val, err, runs)
		}
	}
}

func TestProfileProbeCacheGetRenewAndLauncherProfileEnv(t *testing.T) {
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	home := t.TempDir()
	cache := NewProfileProbeCacheWithClock(clock)
	runs := 0
	fp := "fp1"
	take := func(ctx context.Context, launcher string, args []string) (mprobe.Probe, bool, error) {
		return TakeProbe(
			ctx,
			launcher,
			args,
			func(context.Context, string) (string, error) { return "", nil },
			func(context.Context, string, ...string) (mprobe.Probe, error) {
				runs++
				return mprobe.Probe{
					Agent:  "claude",
					File:   "/tmp/work-wrapper",
					FileFP: fp,
					Env:    map[string]string{"CLAUDE_CONFIG_DIR": "/profiles/work"},
				}, nil
			},
			func(string) string { return fp },
		)
	}

	env, err := cache.LauncherProfileEnv(context.Background(), home, "work", func(string) string { return fp }, take)
	if err != nil || env["CLAUDE_CONFIG_DIR"] != "/profiles/work" || runs != 1 {
		t.Fatalf("LauncherProfileEnv = (%v, %v) runs=%d", env, err, runs)
	}
	// Cached hit does not re-probe.
	env, err = cache.LauncherProfileEnv(context.Background(), home, "work", func(string) string { return fp }, take)
	if err != nil || env["CLAUDE_CONFIG_DIR"] != "/profiles/work" || runs != 1 {
		t.Fatalf("cached LauncherProfileEnv = (%v, %v) runs=%d", env, err, runs)
	}
	// Not due for renewal yet.
	if got := cache.RenewHome(context.Background(), home, func(string) string { return fp }, take); got != 0 {
		t.Fatalf("premature renew = %d, want 0", got)
	}
	// Advance into renewal window: RenewHome refreshes once and preserves last-used timestamp.
	key := ProfileProbeKey(home, "work", nil)
	_, usedBefore, _ := cache.EntryTimes(key)
	advance(ProfileProbeFresh - ProfileProbeRenew/2)
	if got := cache.RenewHome(context.Background(), home, func(string) string { return fp }, take); got != 1 || runs != 2 {
		t.Fatalf("due renew = %d runs=%d, want 1/2", got, runs)
	}
	_, usedAfter, _ := cache.EntryTimes(key)
	if !usedAfter.Equal(usedBefore) {
		t.Fatalf("renewal changed used timestamp: %v -> %v", usedBefore, usedAfter)
	}
	// Idle past ProfileProbeKeep: no longer renewed.
	advance(ProfileProbeKeep)
	cache.SetHomeTimes(home, clock().Add(-(ProfileProbeFresh - ProfileProbeRenew/2)), clock().Add(-ProfileProbeKeep))
	if got := cache.RenewHome(context.Background(), home, func(string) string { return fp }, take); got != 0 {
		t.Fatalf("idle probe renewed = %d, want 0", got)
	}
}
