package codexdaemon_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
)

// 0.163's control sockets are aliases: only the target Codex itself computes is followed.
func TestCodexSocketPathAlias(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil { // as Codex makes app-server-control/ (a umask may leave it group-writable)
		t.Fatal(err)
	}
	alias := filepath.Join(dir, "app-server-control.sock")
	parent, _ := filepath.EvalSymlinks(dir)
	tmp, _ := filepath.EvalSymlinks("/tmp")
	sum := sha256.Sum256([]byte(filepath.Join(parent, "app-server-control.sock")))
	want := filepath.Join(tmp, "codex-daemon-"+strconv.Itoa(os.Geteuid()), hex.EncodeToString(sum[:]))
	if err := os.Symlink(want, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := codexdaemon.SocketPath(alias); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dangling alias: %v", err)
	}
	if err := os.Mkdir(filepath.Dir(want), 0o700); err == nil {
		t.Cleanup(func() { _ = os.Remove(filepath.Dir(want)) })
	} else if !errors.Is(err, os.ErrExist) {
		t.Fatal(err)
	}
	if err := os.WriteFile(want, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(want) })
	if got, err := codexdaemon.SocketPath(alias); err != nil || got != want {
		t.Errorf("alias: %q %v, want %q", got, err, want)
	}
	other := filepath.Join(dir, "other.sock")
	if err := os.Symlink(filepath.Join(tmp, "somewhere-else"), other); err != nil {
		t.Fatal(err)
	}
	if _, err := codexdaemon.SocketPath(other); err == nil {
		t.Error("a symlink to anywhere else was followed")
	}
	plain := filepath.Join(dir, "plain.sock")
	if got, err := codexdaemon.SocketPath(plain); err != nil || got != plain {
		t.Errorf("plain: %q %v", got, err)
	}
}
