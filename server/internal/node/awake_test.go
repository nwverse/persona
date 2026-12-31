package node

import (
	"context"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/machineops/keepawake"
	"github.com/nwverse/persona/server/internal/testkit"
)

// fakeCaffeinate stands in for /usr/bin/caffeinate: it writes its arguments down and holds for its -t.
func fakeCaffeinate(t *testing.T) (log string) {
	t.Helper()
	dir := t.TempDir()
	log = filepath.Join(dir, "calls")
	bin := filepath.Join(dir, "caffeinate")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho \"$@\" >> "+log+"\nexec sleep \"$3\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	oldPath, oldOS, oldAwake := caffeinatePath, installOS, awake
	caffeinatePath, installOS, awake = bin, "darwin", keepawake.New("darwin", bin, time.Minute)
	t.Cleanup(func() { awake.Forget(); caffeinatePath, installOS, awake = oldPath, oldOS, oldAwake })
	return log
}

func TestIdleSleepHoldFollowsResidentNode(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "caffeinate")
	calls := bin + ".args"
	script := `#!/bin/sh
printf '%s\n' "$*" > "$0.args"
exec sleep 3600
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	oldPath, oldOS := caffeinatePath, installOS
	caffeinatePath, installOS = bin, "darwin"
	t.Cleanup(func() { caffeinatePath, installOS = oldPath, oldOS })
	t.Setenv("PERSONA_NODE_PREVENT_IDLE_SLEEP", "1")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stop := StartIdleSleepHold(ctx, log.Default())
	defer stop()
	waitFor(t, "idle sleep hold started", func() bool { return readFile(t, calls) != "" })
	if args := strings.TrimSpace(readFile(t, calls)); args != "-i -w "+strconv.Itoa(os.Getpid()) {
		t.Fatalf("caffeinate args = %q; want only idle system sleep tied to the resident PID", args)
	}
	cancel()
	stop()
}

// The live screen's connection ends its watch when it closes, once.
func TestTheWatchedConnectionEndsTheWatch(t *testing.T) {
	fakeCaffeinate(t)
	server, client := net.Pipe()
	defer server.Close()
	ended := 0
	c := &watchedConn{Conn: client, done: func() { ended++ }}
	_ = c.Close()
	if ended != 1 {
		t.Fatal(ended)
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, _ := os.ReadFile(p)
	return string(b)
}

// "Lock": the operations' hold goes, then the display sleeps now.
func TestLockScreen(t *testing.T) {
	fakeCaffeinate(t)
	dir := t.TempDir()
	log := filepath.Join(dir, "pmset")
	bin := filepath.Join(dir, "pmset.sh")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho \"$@\" >> "+log+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := pmsetPath
	pmsetPath = bin
	t.Cleanup(func() { pmsetPath = old })
	awake.Operated()
	if err := lockScreen(context.Background()); err != nil {
		t.Fatal(err)
	}
	if awake.Held() != 0 || strings.TrimSpace(readFile(t, log)) != "displaysleepnow" {
		t.Fatalf("held %v, pmset %q", awake.Held(), readFile(t, log))
	}
	installOS = "linux"
	if lockScreen(context.Background()) == nil {
		t.Fatal("only a Mac")
	}
}

// "No auto-lock while the extension is on": held for its window, renewed by each word from the hub, let go when off, by itself when the
// hub says nothing more.
func TestNoLockHoldsUntilLetGoOrRunOut(t *testing.T) {
	testkit.Slow(t, "waits for the 2 s no-lock window to run out")
	log := fakeCaffeinate(t)
	old := noLockFor
	noLockFor = 2 * time.Second
	t.Cleanup(func() { noLockFor = old; noLock.set(false) })
	noLock.set(true)
	if !noLock.held() {
		t.Fatal("held")
	}
	noLock.set(true)
	for deadline := time.Now().Add(3 * time.Second); strings.Count(readFile(t, log), "\n") < 2 && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
	}
	if calls := readFile(t, log); !strings.Contains(calls, "-dims -t 2 -w "+strconv.Itoa(os.Getpid())) || strings.Contains(calls, "-u") {
		t.Fatalf("caffeinate %q: -dims, no -u, its window, tied to node", calls)
	}
	noLock.set(false)
	if noLock.held() {
		t.Fatal("off: let go")
	}
	noLock.set(true)
	start := time.Now()
	// Not said again: it runs out by itself once caffeinate's window is over, whenever the loaded machine gets there.
	for noLock.held() {
		if time.Since(start) > noLockFor+10*time.Second {
			t.Fatal("not said again: run out by itself")
		}
		<-time.After(20 * time.Millisecond)
	}
	if took := time.Since(start); took < noLockFor/2 {
		t.Fatalf("let go after %v, before its %v window", took, noLockFor)
	}
}
