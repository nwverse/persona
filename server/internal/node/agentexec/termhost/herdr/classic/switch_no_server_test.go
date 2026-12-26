package classic

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
)

// What herdr 0.9.5 answers `api snapshot` with in each state of a server, as recorded from it.
const (
	serverUp      = "up"      // it runs, with one pane
	serverDown    = "down"    // it was never started, or has ended
	serverRefuses = "refuses" // it runs, and its socket may not be opened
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
	path, text := down, `Error: Os { code: 13, kind: PermissionDenied, message: "Permission denied" }`
	switch state {
	case serverUp:
		path, text = up, `{"result":{"snapshot":{"panes":[{"pane_id":"w1:p1"}],"agents":[]}}}`
	case serverDown:
		text = `{"error":{"code":"server_not_running","message":"no herdr server is running at ` + dir + `/` + name + `.sock"}}`
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// ErrNoServer is said exactly when no server runs. A server that runs is either read in full or leaves the whole answer
// another error, whatever the others say. It is never host.ErrNotRunning: that is for the caller to conclude.
func TestSwitchTellsNoServerFromOneThatCannotBeAsked(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("named Unix sessions")
	}
	t.Setenv("HERDR_SESSION", "")
	dir := t.TempDir()
	bin := fakeHerdrCLI(t, dir)
	states := []string{serverUp, serverDown, serverRefuses}
	rapid.Check(t, func(r *rapid.T) {
		installed := rapid.Bool().Draw(r, "installed")
		alone := rapid.Bool().Draw(r, "alone") // a node with a session of its own looks at no other
		own := rapid.SampledFrom(states).Draw(r, "own")
		c := &herdr.Client{Bin: bin, Socket: filepath.Join(dir, "own.sock")}
		if !installed {
			c.Bin = "herdr-is-not-installed"
		}
		setServer(t, dir, "own", own)
		sessions := &Sessions{Own: c, List: c.ListSessions, At: time.Now(), Sessions: map[string]*Session{}}
		var rows, want []string
		refuses, named := own == serverRefuses, 0
		for _, name := range []string{"dev", "ops"} {
			state := rapid.SampledFrom(append(states, "none")).Draw(r, name)
			if state == "none" {
				continue
			}
			setServer(t, dir, name, state)
			socket := filepath.Join(dir, name+".sock")
			running := state != serverDown
			rows = append(rows, fmt.Sprintf(`{"default":false,"name":%q,"running":%t,"socket_path":%q}`, name, running, socket))
			if running && !alone {
				sessions.Sessions[name] = &Session{name: name, c: c.ForSession(name, socket)}
				named++
				refuses = refuses || state == serverRefuses
				want = append(want, herdr.QualifyID(name, "w1:p1"))
			}
		}
		if own == serverUp {
			want = append(want, "w1:p1")
		}
		if err := os.WriteFile(filepath.Join(dir, "list"), []byte(`{"sessions":[`+strings.Join(rows, ",")+`]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		h := NewHost(c, sessions)
		if alone {
			h = NewHost(c, nil)
		}
		l, err := h.SnapshotStrictAll(context.Background())
		none := installed && own == serverDown && named == 0 || !installed && named == 0
		switch {
		case none:
			if !errors.Is(err, ErrNoServer) || errors.Is(err, host.ErrNotRunning) {
				r.Fatalf("no server runs: %v, want only ErrNoServer", err)
			}
		case !installed || refuses:
			if err == nil || errors.Is(err, ErrNoServer) {
				r.Fatalf("a server that cannot be asked gave %v, want an error that is not ErrNoServer", err)
			}
		default:
			if err != nil {
				r.Fatalf("every running server answered: %v", err)
			}
			var got []string
			for _, p := range l.Panes {
				got = append(got, p.PaneID)
			}
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				r.Fatalf("panes %v, want %v", got, want)
			}
		}
	})
}
