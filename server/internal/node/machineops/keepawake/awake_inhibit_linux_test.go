package keepawake

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// fakeInhibit puts a systemd-inhibit on PATH that refuses the locks named in refuse, logs the one it grants, and logs
// "released" when the command it wraps ends, which is when the real one drops its lock.
func fakeInhibit(t *testing.T, refuse string) (log string) {
	t.Helper()
	log = filepath.Join(t.TempDir(), "log")
	bin := script(t, "systemd-inhibit", `what=${1#--what=}
while [ "${1#--}" != "$1" ]; do shift; done
[ "$what" = "`+refuse+`" ] && exit 1
echo "held $what" >>'`+log+`'
"$@"
echo released >>'`+log+`'
`)
	t.Setenv("PATH", filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

func TestLinuxHoldsUntilTheLastViewerLeaves(t *testing.T) {
	log := fakeInhibit(t, "")
	h := New("linux", "", time.Minute)
	first, second := h.Watch(), h.Watch()
	eventually(t, "held", func() bool { return read(log) == "held idle:sleep\n" })
	first()
	first() // leaving twice does not take the other viewer's hold
	if h.Held() <= 0 || read(log) != "held idle:sleep\n" {
		t.Fatalf("one viewer left: held %v, log %q", h.Held(), read(log))
	}
	second()
	eventually(t, "released", func() bool { return read(log) == "held idle:sleep\nreleased\n" })
	if h.Held() != 0 {
		t.Fatal(h.Held())
	}
}

// A node run as a service is refused the sleep lock and still gets the idle one.
func TestLinuxFallsBackToTheIdleLock(t *testing.T) {
	log := fakeInhibit(t, "idle:sleep")
	h := New("linux", "", time.Minute)
	done := h.Watch()
	eventually(t, "held", func() bool { return read(log) == "held idle\n" })
	done()
	eventually(t, "released", func() bool { return strings.Contains(read(log), "released") })
}

func TestLinuxWithoutSystemdInhibitHoldsNothing(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	h := New("linux", "", time.Minute)
	h.Operated()
	defer h.Forget() // or its retry outlives this test and takes the next one's fake
	done := h.Watch()
	defer done()
	if h.Held() != 0 {
		t.Fatal(h.Held())
	}
}

func TestLinuxRefusedHoldsNothing(t *testing.T) {
	fakeInhibit(t, "")
	bin := script(t, "systemd-inhibit", "exit 1\n")
	t.Setenv("PATH", filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
	h := New("linux", "", time.Hour)
	defer h.Watch()()
	eventually(t, "refused", func() bool { return h.Held() == 0 })
}

// One lock lasts as long as it is wanted: past the window while watched, and until the window ends after an operation.
func TestLinuxKeepsOneLockAsLongAsWanted(t *testing.T) {
	log := fakeInhibit(t, "")
	h := New("linux", "", time.Second)
	done := h.Watch()
	<-time.After(2 * time.Second)
	if got := read(log); got != "held idle:sleep\n" {
		t.Fatalf("watched past the window: log %q", got)
	}
	done()
	eventually(t, "released", func() bool { return read(log) == "held idle:sleep\nreleased\n" })
	h.Operated()
	eventually(t, "released after the operation's window",
		func() bool { return read(log) == strings.Repeat("held idle:sleep\nreleased\n", 2) })
}

// The node is killed with a viewer connected: its pipe closes and the lock goes with it.
func TestLinuxLetsGoWhenTheNodeExits(t *testing.T) {
	if os.Getenv("KEEPAWAKE_CHILD") != "" {
		h := New("linux", "", time.Hour)
		h.Watch()
		fmt.Println("watching", h.Held() > 0)
		<-time.After(time.Hour)
	}
	log := fakeInhibit(t, "")
	child := exec.Command(os.Args[0], "-test.run=^TestLinuxLetsGoWhenTheNodeExits$")
	child.Env = append(os.Environ(), "KEEPAWAKE_CHILD=1")
	out, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill() })
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || line != "watching true\n" {
		t.Fatalf("child said %q, %v", line, err)
	}
	eventually(t, "held", func() bool { return read(log) == "held idle:sleep\n" })
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = child.Wait()
	eventually(t, "released", func() bool { return strings.Contains(read(log), "released") })
}

// The real systemd-inhibit on this computer (PERSONA_AWAKE_E2E=1).
func TestAwakeOnThisLinux(t *testing.T) {
	if os.Getenv("PERSONA_AWAKE_E2E") == "" {
		t.Skip("holds this computer awake for a moment: PERSONA_AWAKE_E2E=1")
	}
	listed := func() string {
		out, _ := exec.Command("systemd-inhibit", "--list", "--no-pager").Output()
		return regexp.MustCompile(`(?m)^.*Persona.*$`).FindString(string(out))
	}
	h := New("linux", "", time.Minute)
	done := h.Watch()
	var line string
	eventually(t, "listed", func() bool { line = listed(); return line != "" })
	t.Log(strings.Join(strings.Fields(line), " "))
	done()
	eventually(t, "let go", func() bool { return listed() == "" })
}
