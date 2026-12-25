package herdr

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

func TestNoServerIsOnlyAServerThatIsNotThere(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix sockets")
	}
	dir := t.TempDir()
	listening, left := filepath.Join(dir, "up.sock"), filepath.Join(dir, "left.sock")
	up, err := Listen(listening)
	if err != nil {
		t.Fatal(err)
	}
	defer up.Close()
	ended, err := net.ListenUnix("unix", &net.UnixAddr{Name: left, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ended.SetUnlinkOnClose(false) // a server that was killed leaves its socket file
	_ = ended.Close()
	missing := &exec.Error{Name: "herdr", Err: exec.ErrNotFound}
	for _, tc := range []struct {
		name, socket string
		err          error
		want         bool
	}{
		{"no error", "", nil, false},
		{"herdr says none runs", listening, fmt.Errorf("snapshot: %w", &Error{Code: "server_not_running"}), true},
		{"another answer of herdr", "", &Error{Code: "invalid_request"}, false},
		{"may not open the socket", "", fmt.Errorf("%w: %w", errNoSocket, fs.ErrPermission), false},
		{"no answer in time", "", context.DeadlineExceeded, false},
		{"answer cut short", "", ErrTruncated, false},
		{"not installed", filepath.Join(dir, "none.sock"), missing, true},
		{"not installed, no socket known", "", missing, true},
		{"not installed, a killed server's socket file", left, missing, true},
		{"not found, yet its server runs", listening, missing, false},
		{"the command failed", "", errors.New("exit status 1"), false},
	} {
		c := &Client{Socket: tc.socket}
		if got := c.NoServer(t.Context(), tc.err); got != tc.want {
			t.Errorf("%s: NoServer = %t, want %t", tc.name, got, tc.want)
		}
	}
}
