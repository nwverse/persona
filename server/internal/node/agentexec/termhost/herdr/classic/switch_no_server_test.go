package classic

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
)

// The states of a server, with what herdr 0.9.5 answers in each, as recorded from it.
const (
	serverUp      = "up"      // it runs, with one pane
	serverDown    = "down"    // it was never started, or has ended
	serverRefuses = "refuses" // it runs, and its socket may not be opened
	serverLost    = "lost"    // it runs, and herdr says it does not: its socket file is gone, or its queue is full
)

// fakeHerdrCLI is a herdr command in dir: the list and each server's answer are the files the test writes there.
func fakeHerdrCLI(t *testing.T, dir string) string {
	t.Helper()
	bin := filepath.Join(dir, "herdr")
	script := `#!/bin/sh
case "$*" in
 "session list --json") exec cat "` + dir + `/list" ;;
 "api snapshot")
  s=${HERDR_SESSION:-own}
  [ -f "` + dir + `/$s.up" ] && exec cat "` + dir + `/$s.up"
  cat "` + dir + `/$s.err" >&2
  exit 1 ;;
esac
exit 1
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

func setServer(t testing.TB, dir, name, state string) {
	t.Helper()
	up, down := filepath.Join(dir, name+".up"), filepath.Join(dir, name+".err")
	_ = os.Remove(up)
	path, text := down, `{"error":{"code":"server_not_running","message":"no herdr server is running at `+dir+`/`+name+`.sock"}}`
	switch state {
	case serverUp:
		path, text = up, `{"result":{"snapshot":{"panes":[{"pane_id":"w1:p1"}],"agents":[]}}}`
	case serverRefuses:
		text = `Error: Os { code: 13, kind: PermissionDenied, message: "Permission denied" }`
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// NoServer says yes exactly when no server this node drives runs, whatever herdr says of them, and never when the
// system cannot tell. The strict look itself never gives host.ErrNotRunning: what cleans up after a session reads it.
func TestNoServerOnlyWhenNoneOfThemRuns(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("named Unix sessions")
	}
	t.Setenv("HERDR_SESSION", "")
	dir := t.TempDir()
	bin := fakeHerdrCLI(t, dir)
	states := []string{serverUp, serverDown, serverRefuses, serverLost}
	rapid.Check(t, func(r *rapid.T) {
		installed := rapid.Bool().Draw(r, "installed")
		alone := rapid.Bool().Draw(r, "alone") // a node with a session of its own looks at no other
		blind := rapid.IntRange(0, 5).Draw(r, "blind") == 0
		c := &herdr.Client{Bin: bin, Socket: filepath.Join(dir, "herdr.sock")}
		if !installed {
			c.Bin = "herdr-is-not-installed"
		}
		own := rapid.SampledFrom(states).Draw(r, "own")
		setServer(t, dir, "own", own)
		// Held as well: a herdr of another configuration, and another node's session.
		held := []string{"/elsewhere/herdr/herdr.sock", "/elsewhere/herdr/sessions/dev/herdr.sock",
			filepath.Join(dir, "sessions", "persona-0a1b2c3d", "herdr.sock"), filepath.Join(dir, "herdr-client.sock")}
		runs := own != serverDown
		if runs {
			held = append(held, c.Socket)
		}
		named := &Sessions{Own: c, List: c.ListSessions, At: time.Now(), Sessions: map[string]*Session{}}
		var rows []string
		for _, name := range []string{"dev", "ops"} {
			state := rapid.SampledFrom(append(states, "none")).Draw(r, name)
			if state == "none" {
				continue
			}
			setServer(t, dir, name, state)
			socket := filepath.Join(dir, "sessions", name, "herdr.sock")
			blocked := rapid.IntRange(0, 3).Draw(r, name+" blocked") == 0 // the user keeps it out of Persona
			if blocked {
				named.SetBlocked([]string{name})
			}
			listed := state == serverUp // the only state herdr lists as running
			rows = append(rows, fmt.Sprintf(`{"default":false,"name":%q,"running":%t,"socket_path":%q}`, name, listed, socket))
			if listed && !blocked && installed {
				named.Sessions[name] = &Session{name: name, c: c.ForSession(name, socket)}
			}
			if state != serverDown {
				held = append(held, socket)
				runs = runs || !alone && !blocked
			}
			if blocked {
				break // SetBlocked keeps one list: the next name would lift this one
			}
		}
		if err := os.WriteFile(filepath.Join(dir, "list"), []byte(`{"sessions":[`+strings.Join(rows, ",")+`]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if alone {
			named = nil
		}
		h := NewHost(c, named)
		h.deps.heldSockets = func(context.Context) ([]string, error) {
			if blind {
				return nil, errors.New("the system does not tell")
			}
			return held, nil
		}
		_, err := h.SnapshotStrictAll(context.Background())
		if errors.Is(err, host.ErrNotRunning) {
			r.Fatalf("the strict look concluded by itself that nothing runs: %v", err)
		}
		if got, want := h.NoServer(context.Background(), err), !runs && !blind; got != want {
			r.Fatalf("NoServer = %t, want %t (the look gave %v)", got, want, err)
		}
	})
}
