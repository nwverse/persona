package noderunner

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A normal short data directory keeps the conventional <dataDir>/run/runners layout.
func TestRunnerRootKeepsConventionalLayout(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".persona")
	root := runnerRoot(dir, "conv-1234")
	if want := filepath.Join(dir, "run", "runners"); root != want {
		t.Fatalf("runnerRoot = %q, want conventional %q", root, want)
	}
	socket, meta, err := paths(dir, "conv-1234")
	if err != nil {
		t.Fatal(err)
	}
	if socket != filepath.Join(want, "conv-1234.sock") || meta != filepath.Join(want, "conv-1234.json") {
		t.Fatalf("paths = %q, %q under %q", socket, meta, want)
	}
}

// An over-long data directory (the shape t.TempDir() takes in the node tests, with the long test name) would put the
// conventional socket past the Linux AF_UNIX 108-byte sun_path limit. The resolver must map every name to the same
// deterministic short mirror root, and that socket must still bind, accept reconnects and be reclaimed.
func TestLongDataDirSocketFallbackBindsReconnectsAndReclaims(t *testing.T) {
	longDir := filepath.Join(t.TempDir(), strings.Repeat("d", 90), ".persona")
	conv := "473bf0a1-3b66-4053-9849-221707e79727"

	conventional := filepath.Join(conventionalRoot(longDir), conv+".sock")
	if len(conventional) <= 108 {
		t.Fatalf("test setup must exceed AF_UNIX limit: conventional path is %d bytes", len(conventional))
	}

	socket, meta, err := paths(longDir, conv)
	if err != nil {
		t.Fatal(err)
	}
	if len(socket) > unixSocketSafeLen {
		t.Fatalf("fallback socket path still %d bytes: %s", len(socket), socket)
	}
	if socket == conventional {
		t.Fatal("the over-long conventional path was not shortened")
	}
	// Deterministic: a restarted node resolving the same data directory gets the identical path.
	if again, _, err := paths(longDir, conv); err != nil || again != socket {
		t.Fatalf("path resolution not deterministic: first %q again %q err %v", socket, again, err)
	}
	if filepath.Dir(socket) != filepath.Dir(meta) {
		t.Fatalf("socket and metadata must share the resolved root: %q vs %q", socket, meta)
	}

	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("bind on the shortened socket failed: %v", err)
	}
	defer ln.Close()
	accepted := make(chan struct{}, 2)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted <- struct{}{}
			_ = c.Close()
		}
	}()
	dial := func() {
		t.Helper()
		c, err := net.DialTimeout("unix", socket, 2*time.Second)
		if err != nil {
			t.Fatalf("dial the shortened socket: %v", err)
		}
		_ = c.Close()
	}
	dial() // first connection
	select {
	case <-accepted:
	case <-time.After(2 * time.Second):
		t.Fatal("listener did not accept the first connection")
	}
	dial() // reconnect after the first client closed
	select {
	case <-accepted:
	case <-time.After(2 * time.Second):
		t.Fatal("listener did not accept the reconnect")
	}

	// Cleanup through the production Reclaim path removes the short socket name for the long data directory.
	if _, err := Reclaim(context.Background(), longDir, conv); err != nil {
		t.Fatalf("Reclaim: %v", err)
	}
	if _, err := os.Lstat(socket); !os.IsNotExist(err) {
		t.Fatalf("short socket name still present after Reclaim: stat err=%v", err)
	}
}
