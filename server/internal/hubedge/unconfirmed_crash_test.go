//go:build unix

package hubedge

import (
	"context"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUnconfirmedUpdateCrashKeepsConfirmWatchdog(t *testing.T) {
	restored := make(chan int64, 2)
	var te *testEdge
	te = startEdge(t, "v1", func(o *Options) {
		o.ConfirmWait = 2500 * time.Millisecond
		o.RestoreUpdate = func(build int64, cause error) (string, bool, error) {
			if cause != nil {
				t.Errorf("RestoreUpdate cause = %v, want nil", cause)
			}
			restored <- build
			return te.binary("v1"), true, nil
		}
	})

	q := url.Values{"to": {te.binary("v2")}, "expect": {"2"}, "kind": {KindUpdate}}
	go func() { _, _ = te.get("/switch?" + q.Encode()) }()
	te.waitFor("v2")

	// Crash the unconfirmed v2 slot (exit code 1, not RespawnCode).
	_, _ = te.get("/crash")

	select {
	case b := <-restored:
		if b != 2 {
			t.Fatalf("restored build %d, want 2", b)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("confirmation watchdog was disarmed after unconfirmed slot crashed")
	}
	te.waitFor("v1")
}

func TestUnconfirmedDuringRetryBackoffClearsRetryAndStartsRestored(t *testing.T) {
	dir, err := os.MkdirTemp("", "edge")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	v1Bin := filepath.Join(dir, "v1")
	if err := os.Symlink(self, v1Bin); err != nil {
		t.Fatal(err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	t.Setenv(envTestPort, port)

	runDir := filepath.Join(dir, "run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}

	staleRetry := make(chan time.Time, 1)
	staleRetry <- time.Now()

	ctx, cancel := context.WithCancel(context.Background())
	e := &edge{
		ctx:          ctx,
		gate:         make(chan struct{}),
		held:         true,
		confirmBuild: 2,
		confirmBy:    time.NewTimer(time.Hour),
		failures:     3,
		retry:        staleRetry,
		retryBinary:  filepath.Join(dir, "v2"),
		o: Options{
			Listeners:    []net.Listener{ln},
			RunDir:       runDir,
			Logf:         func(string, ...any) {},
			StandbyWait:  10 * time.Second,
			ReleaseWait:  5 * time.Second,
			ActivateWait: 10 * time.Second,
			ConfirmWait:  time.Second,
			RestoreUpdate: func(build int64, cause error) (string, bool, error) {
				if build != 2 || cause != nil {
					t.Errorf("RestoreUpdate(%d, %v), want (2, nil)", build, cause)
				}
				return v1Bin, true, nil
			},
		},
	}
	t.Cleanup(func() {
		cancel()
		e.stop()
	})

	if err := e.unconfirmed(); err != nil {
		t.Fatalf("unconfirmed() returned %v, want nil", err)
	}
	if e.retry != nil || e.retryBinary != "" {
		t.Fatalf("stale retry state remained after rollback: retry=%v retryBinary=%q", e.retry != nil, e.retryBinary)
	}
	if e.failures != 0 {
		t.Fatalf("failures = %d after rollback, want 0", e.failures)
	}
	cur := e.current()
	if cur == nil || cur.binary != v1Bin || cur.hello.Build != 1 {
		t.Fatalf("active slot after rollback = %+v, want v1 build 1", cur)
	}
}

func TestUnconfirmedMaxFailedStartsTriggersRestore(t *testing.T) {
	dir, err := os.MkdirTemp("", "edge")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	v1Bin := filepath.Join(dir, "v1")
	if err := os.Symlink(self, v1Bin); err != nil {
		t.Fatal(err)
	}
	v2Bin := filepath.Join(dir, "v2")
	if err := os.Symlink(self, v2Bin); err != nil {
		t.Fatal(err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	t.Setenv(envTestPort, port)

	runDir := filepath.Join(dir, "run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}

	restored := make(chan int64, 1)
	crashed := &proc{
		name:     "b",
		binary:   v2Bin,
		msgs:     make(chan Msg),
		exited:   make(chan struct{}),
		exitCode: 1,
		started:  time.Now(),
	}
	close(crashed.exited)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gate := make(chan struct{})
	close(gate)
	e := &edge{
		ctx:          ctx,
		active:       crashed,
		gate:         gate,
		served:       "b",
		confirmBuild: 2,
		confirmBy:    time.NewTimer(time.Hour),
		failures:     maxFailedStarts - 1,
		reqs:         make(chan switchReq),
		o: Options{
			Listeners:    []net.Listener{ln},
			RunDir:       runDir,
			Logf:         func(string, ...any) {},
			StandbyWait:  10 * time.Second,
			ReleaseWait:  5 * time.Second,
			ActivateWait: 10 * time.Second,
			ConfirmWait:  time.Hour,
			RestoreUpdate: func(build int64, cause error) (string, bool, error) {
				restored <- build
				return v1Bin, true, nil
			},
		},
	}

	done := make(chan error, 1)
	go func() { done <- e.supervise() }()

	select {
	case b := <-restored:
		if b != 2 {
			t.Fatalf("restored build %d, want 2", b)
		}
	case err := <-done:
		t.Fatalf("supervise exited (%v) without calling RestoreUpdate on maxFailedStarts", err)
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for RestoreUpdate on maxFailedStarts")
	}

	// Wait until the restored v1 slot becomes active, then shut down cleanly.
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		if cur := e.current(); cur != nil && strings.HasSuffix(cur.binary, "v1") {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("supervise exited early after restore: %v", err)
		case <-deadline.C:
			t.Fatal("restored v1 slot never became active")
		case <-tick.C:
		}
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("supervise shutdown error = %v, want nil", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("supervise did not exit after cancel")
	}
}
