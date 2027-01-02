package agy_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"pgregory.net/rapid"
)

const (
	rootsTestID   = "11111111-2222-4333-8444-555555555555"
	rootsTestPane = "w1:p1"
)

func seedBrainDir(t *testing.T, root, conv string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, "brain", conv), 0o700); err != nil {
		t.Fatal(err)
	}
}

// The environment names the directory: ANTIGRAVITY_CLI_CONFIG_DIR first, else HOME's default (#17097).
func TestAgyRootOfEnvironment(t *testing.T) {
	for _, c := range []struct{ env, want string }{
		{"PATH=/bin\x00HOME=/home/u/profiles/a2\x00", filepath.Join("/home/u/profiles/a2", ".gemini", "antigravity-cli")},
		{"HOME=/home/u\x00ANTIGRAVITY_CLI_CONFIG_DIR=/data/agy-2\x00", "/data/agy-2"},
		{"HOME=/tmp/h\x00ANTIGRAVITY_CLI_CONFIG_DIR=/tmp/cfg\x00", "/tmp/cfg"},
		{"PATH=/bin\x00", ""},
		{"PATH=/bin\x00HOME=/Users/Jane Doe\x00", filepath.Join("/Users/Jane Doe", ".gemini", "antigravity-cli")},
		{"HOME=/Users/Jane Doe\x00ANTIGRAVITY_CLI_CONFIG_DIR=/Users/Jane Doe/My Profiles/agy 2\x00", "/Users/Jane Doe/My Profiles/agy 2"},
		{"CMD=env HOME=/tmp/wrong agy\x00HOME=/home/real\x00", filepath.Join("/home/real", ".gemini", "antigravity-cli")},
		{"CMD=env HOME=/tmp/wrong agy\x00HOME=/Users/Jane Doe\x00", filepath.Join("/Users/Jane Doe", ".gemini", "antigravity-cli")},
		{"NOTE=see ANTIGRAVITY_CLI_CONFIG_DIR=/wrong\x00ANTIGRAVITY_CLI_CONFIG_DIR=/real/agy\x00", "/real/agy"},
		{"ANTIGRAVITY_CLI_CONFIG_DIR=\x00HOME=/home/fallback\x00", filepath.Join("/home/fallback", ".gemini", "antigravity-cli")},
		{"agy --flag HOME=/Users/Jane Doe PATH=/usr/bin\n", filepath.Join("/Users/Jane Doe", ".gemini", "antigravity-cli")},
		{"agy ANTIGRAVITY_CLI_CONFIG_DIR=/Users/Jane Doe/agy work HOME=/Users/Jane Doe PATH=/usr/bin\n", "/Users/Jane Doe/agy work"},
		{"agy ANTIGRAVITY_CLI_CONFIG_DIR=/Users/Jane Doe/agy work PATH=/usr/bin\n", "/Users/Jane Doe/agy work"},
		{"agy ANTIGRAVITY_CLI_CONFIG_DIR= HOME=/Users/Jane Doe PATH=/usr/bin\n", filepath.Join("/Users/Jane Doe", ".gemini", "antigravity-cli")},
		{"agy\tANTIGRAVITY_CLI_CONFIG_DIR=/opt/agy-tab\tPATH=/usr/bin\n", "/opt/agy-tab"},
		{"agy\tHOME=/Users/Jane Doe\tTERM=xterm\n", filepath.Join("/Users/Jane Doe", ".gemini", "antigravity-cli")},
	} {
		if got := agy.RootFromEnvBytes([]byte(c.env)); got != c.want {
			t.Errorf("RootFromEnvBytes(%q) = %q, want %q", c.env, got, c.want)
		}
	}
}

func TestAgyRootForCoalescesConcurrentScans(t *testing.T) {
	def := filepath.Join(t.TempDir(), "default")
	other := filepath.Join(t.TempDir(), "account-2", ".gemini", "antigravity-cli")
	seedBrainDir(t, other, rootsTestID)

	at := time.Date(2026, 11, 27, 18, 0, 0, 0, time.UTC)
	var book agy.RootBook
	reported := []agy.ReportedPane{agy.NewReportedPane(rootsTestPane, rootsTestID)}

	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	readPane := func(_ context.Context, pane string) []string {
		if calls.Add(1) == 1 {
			close(started)
			<-release
		}
		if pane == rootsTestPane {
			return []string{other}
		}
		return nil
	}
	resolve := func() string {
		return book.Resolve(def, rootsTestID, nil, nil, nil, func() bool {
			return book.ScanReported(t.Context(), def, reported, func(ctx context.Context, pane string) bool {
				return book.ScanPane(ctx, def, pane, func() time.Time { return at }, agy.RootsRescan, readPane)
			})
		})
	}

	firstDone := make(chan string, 1)
	go func() { firstDone <- resolve() }()
	<-started

	secondDone := make(chan string, 1)
	go func() { secondDone <- resolve() }()

	timer := time.NewTimer(30 * time.Millisecond)
	defer timer.Stop()
	select {
	case got := <-secondDone:
		close(release)
		<-firstDone
		t.Fatalf("overlapping Resolve returned early while initial scan was in flight: %q", got)
	case <-timer.C:
	}

	close(release)
	got1 := <-firstDone
	got2 := <-secondDone
	if calls.Load() != 1 {
		t.Fatalf("readPane calls = %d, want 1", calls.Load())
	}
	if got1 != other || got2 != other {
		t.Fatalf("concurrent Resolve = (%q, %q), want both %q", got1, got2, other)
	}
}

func TestAgyRootForEmptyPaneListDoesNotBurnRescanCooldown(t *testing.T) {
	def := filepath.Join(t.TempDir(), "default")
	other := filepath.Join(t.TempDir(), "account-2", ".gemini", "antigravity-cli")
	seedBrainDir(t, other, rootsTestID)

	at := time.Date(2026, 11, 27, 18, 0, 0, 0, time.UTC)
	var book agy.RootBook
	var reported []agy.ReportedPane
	var asked []string
	readPane := func(_ context.Context, pane string) []string {
		asked = append(asked, pane)
		if pane == rootsTestPane {
			return []string{other}
		}
		return nil
	}
	resolve := func() string {
		return book.Resolve(def, rootsTestID, nil, nil, nil, func() bool {
			return book.ScanReported(t.Context(), def, reported, func(ctx context.Context, pane string) bool {
				return book.ScanPane(ctx, def, pane, func() time.Time { return at }, agy.RootsRescan, readPane)
			})
		})
	}

	// Before any multi-account pane is reported, Resolve falls back to default without scanning.
	if got := resolve(); got != def {
		t.Fatalf("initial Resolve = %q, want default %q", got, def)
	}
	if len(asked) != 0 {
		t.Fatalf("unexpected pane scan before pane existed: %v", asked)
	}

	// One second later (well inside RootsRescan), the pane appears and must be discovered immediately.
	at = at.Add(time.Second)
	reported = []agy.ReportedPane{agy.NewReportedPane(rootsTestPane, rootsTestID)}

	if got := resolve(); got != other {
		t.Fatalf("Resolve after pane appeared = %q, want %q", got, other)
	}
	if strings.Join(asked, ",") != rootsTestPane {
		t.Fatalf("asked panes = %v, want [%s]", asked, rootsTestPane)
	}
}

func TestAgyRootForScansNewlyStartedPaneWithinCooldown(t *testing.T) {
	def := filepath.Join(t.TempDir(), "default")
	const (
		pane2 = "w1:p2"
		conv2 = "22222222-2222-4222-8222-222222222222"
	)
	other1 := filepath.Join(t.TempDir(), "account-2", ".gemini", "antigravity-cli")
	other2 := filepath.Join(t.TempDir(), "account-3", ".gemini", "antigravity-cli")
	seedBrainDir(t, other1, rootsTestID)
	seedBrainDir(t, other2, conv2)

	at := time.Date(2026, 11, 27, 18, 0, 0, 0, time.UTC)
	var book agy.RootBook
	var reported []agy.ReportedPane
	var asked []string
	roots := map[string][]string{
		rootsTestPane: {other1},
		pane2:         {other2},
	}
	readPane := func(_ context.Context, pane string) []string {
		asked = append(asked, pane)
		return roots[pane]
	}
	resolve := func(conv string) string {
		return book.Resolve(def, conv, nil, nil, nil, func() bool {
			return book.ScanReported(t.Context(), def, reported, func(ctx context.Context, pane string) bool {
				return book.ScanPane(ctx, def, pane, func() time.Time { return at }, agy.RootsRescan, readPane)
			})
		})
	}

	reported = []agy.ReportedPane{agy.NewReportedPane(rootsTestPane, rootsTestID)}
	if got := resolve(rootsTestID); got != other1 {
		t.Fatalf("first Resolve = %q, want %q", got, other1)
	}

	// Five seconds later (inside RootsRescan), a second pane starts in another account's root.
	at = at.Add(5 * time.Second)
	reported = []agy.ReportedPane{
		agy.NewReportedPane(rootsTestPane, rootsTestID),
		agy.NewReportedPane(pane2, conv2),
	}
	if got := resolve(conv2); got != other2 {
		t.Fatalf("second Resolve = %q, want %q", got, other2)
	}
	if strings.Join(asked, ",") != rootsTestPane+","+pane2 {
		t.Fatalf("asked panes = %v, want [%s %s]", asked, rootsTestPane, pane2)
	}
}

func TestAgyRootForThrottlesRepeatedScansOfSamePane(t *testing.T) {
	def := filepath.Join(t.TempDir(), "default")
	at := time.Date(2026, 11, 27, 18, 0, 0, 0, time.UTC)
	var book agy.RootBook
	reported := []agy.ReportedPane{agy.NewReportedPane(rootsTestPane, rootsTestID)}
	var asked []string
	readPane := func(_ context.Context, pane string) []string {
		asked = append(asked, pane)
		return nil
	}
	resolve := func() string {
		return book.Resolve(def, rootsTestID, nil, nil, nil, func() bool {
			return book.ScanReported(t.Context(), def, reported, func(ctx context.Context, pane string) bool {
				return book.ScanPane(ctx, def, pane, func() time.Time { return at }, agy.RootsRescan, readPane)
			})
		})
	}

	if got := resolve(); got != def {
		t.Fatalf("first Resolve = %q, want default %q", got, def)
	}
	if len(asked) != 1 {
		t.Fatalf("first asked = %v, want 1 scan", asked)
	}

	// Within RootsRescan, the same pane must not be rescanned.
	at = at.Add(10 * time.Second)
	if got := resolve(); got != def {
		t.Fatalf("throttled Resolve = %q, want default %q", got, def)
	}
	if len(asked) != 1 {
		t.Fatalf("throttled asked = %v, want still 1 scan", asked)
	}

	// Once RootsRescan elapses, the pane may be rescanned.
	at = at.Add(agy.RootsRescan)
	_ = resolve()
	if len(asked) != 2 {
		t.Fatalf("post-cooldown asked = %v, want 2 scans", asked)
	}
}

func TestRootScanBackwardClockStepRescans(t *testing.T) {
	def := filepath.Join(t.TempDir(), "default")
	other := filepath.Join(t.TempDir(), "account-2", ".gemini", "antigravity-cli")
	seedBrainDir(t, other, rootsTestID)

	at := time.Date(2026, 12, 27, 18, 0, 0, 0, time.UTC)
	var book agy.RootBook

	var pidCalls int
	book.ScanPID(def, 42, func() time.Time { return at }, agy.RootsRescan, func(int) string {
		pidCalls++
		return ""
	})
	if pidCalls != 1 {
		t.Fatalf("initial ScanPID calls = %d, want 1", pidCalls)
	}
	// Stepping the clock backward must expire the previous scan timestamp rather than pinning it.
	at = at.Add(-time.Minute)
	book.ScanPID(def, 42, func() time.Time { return at }, agy.RootsRescan, func(int) string {
		pidCalls++
		return other
	})
	if pidCalls != 2 {
		t.Fatalf("ScanPID calls after backward clock step = %d, want 2", pidCalls)
	}

	var paneCalls int
	book.ScanPane(t.Context(), def, rootsTestPane, func() time.Time { return at }, agy.RootsRescan, func(context.Context, string) []string {
		paneCalls++
		return nil
	})
	at = at.Add(-time.Minute)
	book.ScanPane(t.Context(), def, rootsTestPane, func() time.Time { return at }, agy.RootsRescan, func(context.Context, string) []string {
		paneCalls++
		return nil
	})
	if paneCalls != 2 {
		t.Fatalf("ScanPane calls after backward clock step = %d, want 2", paneCalls)
	}
}

func TestRootScanCanceledScanPaneDoesNotBurnCooldown(t *testing.T) {
	def := filepath.Join(t.TempDir(), "default")
	other := filepath.Join(t.TempDir(), "account-2", ".gemini", "antigravity-cli")
	seedBrainDir(t, other, rootsTestID)

	at := time.Date(2026, 12, 27, 18, 0, 0, 0, time.UTC)
	var book agy.RootBook

	ctx, cancel := context.WithCancel(t.Context())
	var calls int
	got := book.ScanPane(ctx, def, rootsTestPane, func() time.Time { return at }, agy.RootsRescan, func(c context.Context, _ string) []string {
		calls++
		cancel()
		return nil
	})
	if got || calls != 1 {
		t.Fatalf("canceled ScanPane got=%v calls=%d, want false/1", got, calls)
	}

	// An immediate retry with a live context must not be throttled by the canceled scan.
	at = at.Add(time.Second)
	got = book.ScanPane(t.Context(), def, rootsTestPane, func() time.Time { return at }, agy.RootsRescan, func(context.Context, string) []string {
		calls++
		return []string{other}
	})
	if !got || calls != 2 {
		t.Fatalf("retry ScanPane after cancel got=%v calls=%d, want true/2", got, calls)
	}
}

func TestRootScanThrottlesAndRemembers(t *testing.T) {
	defaultRoot := filepath.Join(t.TempDir(), "default")
	root2 := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root2, "brain"), 0o755); err != nil {
		t.Fatal(err)
	}
	var book agy.RootBook
	now := time.Now()
	var calls atomic.Int32
	readPID := func(int) string {
		calls.Add(1)
		return root2
	}
	book.ScanPID(defaultRoot, 1234, func() time.Time { return now }, 30*time.Second, readPID)
	book.ScanPID(defaultRoot, 1234, func() time.Time { return now.Add(5 * time.Second) }, 30*time.Second, readPID)
	if extra := book.Extra(); calls.Load() != 1 || len(extra) != 1 || extra[0] != root2 {
		t.Fatalf("ScanPID calls=%d extra=%v", calls.Load(), extra)
	}
	book.ScanPID(defaultRoot, 1234, func() time.Time { return now.Add(-time.Minute) }, 30*time.Second, readPID)
	if calls.Load() != 2 {
		t.Fatalf("ScanPID calls after backward clock step = %d, want 2", calls.Load())
	}

	ctx, cancel := context.WithCancel(t.Context())
	var paneCalls int
	book.ScanPane(ctx, defaultRoot, "w1:p1", func() time.Time { return now }, 30*time.Second, func(context.Context, string) []string {
		paneCalls++
		cancel()
		return nil
	})
	book.ScanPane(t.Context(), defaultRoot, "w1:p1", func() time.Time { return now.Add(time.Second) }, 30*time.Second, func(context.Context, string) []string {
		paneCalls++
		return nil
	})
	if paneCalls != 2 {
		t.Fatalf("ScanPane calls after canceled scan = %d, want 2", paneCalls)
	}
	book.ScanPane(t.Context(), defaultRoot, "w1:p1", func() time.Time { return now.Add(-time.Minute) }, 30*time.Second, func(context.Context, string) []string {
		paneCalls++
		return nil
	})
	if paneCalls != 3 {
		t.Fatalf("ScanPane calls after backward clock step = %d, want 3", paneCalls)
	}
}

func TestRapidRootScanDeterministicTieEviction(t *testing.T) {
	root := t.TempDir()
	rapid.Check(t, func(rt *rapid.T) {
		basePID := rapid.IntRange(100, 900).Draw(rt, "basePID")
		t0 := time.Unix(1_700_000_000, 0)
		var book agy.RootBook
		// Fill all 64 slots at identical timestamp t0 with same-width keys "runtime-pid:DDD".
		for i := 0; i < 64; i++ {
			book.ScanPID(root, basePID+i, func() time.Time { return t0 }, time.Minute, func(int) string { return "" })
		}
		// Pick the lexicographically smallest key among the 64 inserted PIDs.
		smallestPID := basePID
		smallestKey := fmt.Sprintf("runtime-pid:%d", basePID)
		for i := 1; i < 64; i++ {
			k := fmt.Sprintf("runtime-pid:%d", basePID+i)
			if k < smallestKey {
				smallestKey = k
				smallestPID = basePID + i
			}
		}
		// Insert a 65th PID at t0: must evict smallestKey deterministically and keep the next entry.
		book.ScanPID(root, basePID+64, func() time.Time { return t0 }, time.Minute, func(int) string { return "" })
		evictedCalled := false
		book.ScanPID(root, smallestPID, func() time.Time { return t0.Add(time.Second) }, time.Minute, func(int) string {
			evictedCalled = true
			return ""
		})
		if !evictedCalled {
			rt.Fatalf("expected %s to be deterministically evicted on tied timestamps", smallestKey)
		}
	})
}
