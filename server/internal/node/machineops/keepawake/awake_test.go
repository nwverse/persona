//go:build !windows

package keepawake

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/testkit"
)

func script(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func read(p string) string {
	b, _ := os.ReadFile(p)
	return string(b)
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for deadline := time.Now().Add(20 * time.Second); !ok(); <-tick.C {
		if time.Now().After(deadline) {
			t.Fatal("never: " + what)
		}
	}
}

// fakeCaffeinate writes its arguments down and holds for its -t.
func fakeCaffeinate(t *testing.T) (bin, log string) {
	t.Helper()
	log = filepath.Join(t.TempDir(), "calls")
	return script(t, "caffeinate", "echo \"$@\" >>'"+log+"'\nexec sleep \"$3\"\n"), log
}

// An operation keeps the Mac awake for a while and no longer; a watched screen as long as it is open, then not at all.
func TestTheMacStaysAwakeWhileOperatedOrWatched(t *testing.T) {
	testkit.Slow(t, "waits out the 4 s awake window twice")
	bin, log := fakeCaffeinate(t)
	const after = 4 * time.Second
	h := New("darwin", bin, after)

	h.Operated()
	if held := h.Held(); held <= 0 || held > after {
		t.Fatalf("an operation: held %v", held)
	}
	eventually(t, "caffeinate ran", func() bool { return read(log) != "" })
	if got, want := strings.TrimSpace(read(log)), "-dimsu -t 4 -w "+strconv.Itoa(os.Getpid()); got != want {
		t.Fatalf("caffeinate %q, want %q", got, want)
	}
	h.Operated()
	if n := strings.Count(read(log), "\n"); n != 1 {
		t.Fatalf("another operation within the window renews nothing yet: %d caffeinates", n)
	}
	eventually(t, "let go after the last operation's window", func() bool { return h.Held() == 0 })

	done := h.Watch()
	<-time.After(after + time.Second)
	if h.Held() <= 0 {
		t.Fatal("watched past the window: still held (renewed)")
	}
	done()
	if h.Held() != 0 {
		t.Fatal("the screen closed, nothing operated lately: let go at once")
	}
}

func TestOtherSystemsHoldNothing(t *testing.T) {
	h := New("freebsd", "", time.Minute)
	h.Operated()
	defer h.Watch()()
	if h.Held() != 0 {
		t.Fatal(h.Held())
	}
}

// The real caffeinate on this Mac (PERSONA_AWAKE_E2E=1): an operation holds the display awake (pmset lists the
// assertion), and nothing of it is left once let go.
func TestAwakeOnThisMac(t *testing.T) {
	if os.Getenv("PERSONA_AWAKE_E2E") == "" || runtime.GOOS != "darwin" {
		t.Skip("holds this Mac's display awake for a moment: PERSONA_AWAKE_E2E=1 on a Mac")
	}
	held := func() bool {
		out, _ := exec.Command("/usr/bin/pmset", "-g", "assertions").Output()
		return regexp.MustCompile(`PreventUserIdleDisplaySleep[^\n]*\n[^\n]*Process ID ` +
			strconv.Itoa(os.Getpid()) + ` `).Match(out)
	}
	h := New("darwin", "/usr/bin/caffeinate", time.Minute)
	h.Operated()
	eventually(t, "held", held)
	h.Forget()
	eventually(t, "let go", func() bool { return !held() })
}

// A hold that dies while the screen is watched is taken again.
func TestAHoldThatDiesIsTakenAgain(t *testing.T) {
	log := filepath.Join(t.TempDir(), "calls")
	h := New("darwin", script(t, "caffeinate", "echo run >>'"+log+"'\n"), 4*time.Second)
	done := h.Watch()
	defer done()
	eventually(t, "taken again", func() bool { return strings.Count(read(log), "\n") >= 2 })
}

// An operation's hold that dies is taken again too.
func TestAnOperationsHoldThatDiesIsTakenAgain(t *testing.T) {
	log := filepath.Join(t.TempDir(), "calls")
	h := New("darwin", script(t, "caffeinate", "echo run >>'"+log+"'\n"), 4*time.Second)
	h.Operated()
	defer h.Forget()
	eventually(t, "taken again", func() bool { return strings.Count(read(log), "\n") >= 2 })
}
