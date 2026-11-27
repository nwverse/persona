package node

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// #18988: on macOS the probe reads a terminal agy's flock through F_GETLK instead of answering unknown, so an idle
// terminal still keeps the companion off its conversation.
func TestAgyPresenceLockStateDarwin(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "presence", agyTestID+".lock")
	if got := agyPresenceLockState(path); got != agyLockMissing {
		t.Fatalf("no file: got %d, want missing", got)
	}
	release := agyPresenceLockFile(t, dir, agyTestID)
	if got := agyPresenceLockState(path); got != agyLockHeld {
		t.Fatalf("flock held: got %d, want held", got)
	}
	if !agyPresenceHeld(dir, agyTestID) {
		t.Fatal("agyPresenceHeld: an idle terminal's lock must count as held")
	}
	release()
	if got := agyPresenceLockState(path); got != agyLockFree {
		t.Fatalf("flock released: got %d, want free", got)
	}
	if err := os.Mkdir(filepath.Join(dir, "presence", "d.lock"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := agyPresenceLockState(filepath.Join(dir, "presence", "d.lock")); got != agyLockMissing {
		t.Fatalf("directory: got %d, want missing", got)
	}
}

func TestAgyPresenceLocksDarwin(t *testing.T) {
	oldRun := agyRunLsof
	t.Cleanup(func() { agyRunLsof = oldRun })
	agyRunLsof = func(_ context.Context, args ...string) ([]byte, int, error) {
		if !slices.Equal(args, []string{"-p", "1234", "-Fn"}) {
			t.Fatalf("unexpected lsof arguments: %q", args)
		}
		return []byte("p1234\nf3\nn/dev/null\nf4\nn/tmp/agy data/presence/" + agyTestID + ".lock\n"), 0, nil
	}
	if got := agyPresenceLocks(1234); got != agyTestID {
		t.Errorf("agyPresenceLocks(1234) = %q, want %q", got, agyTestID)
	}
}

func TestAgyPresenceScanSupportedDarwin(t *testing.T) {
	if !agyPresenceScanSupported() {
		t.Fatal("presence scans should be supported on macOS")
	}
}
