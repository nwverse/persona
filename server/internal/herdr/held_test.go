//go:build linux || darwin

package herdr

import (
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// The test program is herdr.test, so lsof counts it among herdr's processes.
func TestHeldSockets(t *testing.T) {
	t.Setenv("LANG", "") // as a node under launchd has it
	t.Setenv("LC_ALL", "")
	dir := filepath.Join(t.TempDir(), "dé 夹") // i18n-ignore: a folder name that is not ASCII
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "herdr.sock")
	held := func() bool {
		t.Helper()
		paths, err := HeldSockets(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return slices.Contains(paths, path)
	}
	if held() {
		t.Fatal("held before anybody listens")
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	l.SetUnlinkOnClose(false)
	if !held() {
		t.Fatal("a listening server is not among them")
	}
	if err := os.Rename(path, path+".away"); err != nil {
		t.Fatal(err)
	}
	if !held() {
		t.Fatal("a server that lost its socket file is not among them")
	}
	if err := os.Rename(path+".away", path); err != nil {
		t.Fatal(err)
	}
	_ = l.Close()
	if held() {
		t.Fatal("a server that ended is among them, for the file it left")
	}
}
