//go:build unix

package identity

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestHarmonySocketDir(t *testing.T) {
	root, err := os.MkdirTemp("", "sock-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	files := filepath.Join(root, "files")
	if err := os.Mkdir(files, 0700); err != nil {
		t.Fatal(err)
	}
	primary := filepath.Join(files, "persona")
	fallback := filepath.Join(root, "persona-"+strconv.Itoa(os.Geteuid()))
	check := func(want string) {
		t.Helper()
		if got := localSocketDir("persona", "unavailable", files, root); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
	check(primary)
	check(primary)
	if err := os.Chmod(primary, 0755); err != nil {
		t.Fatal(err)
	}
	check(fallback)
	if err := os.Remove(primary); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root, primary); err != nil {
		t.Fatal(err)
	}
	check(fallback)
	if err := os.Chmod(fallback, 0755); err != nil {
		t.Fatal(err)
	}
	check("unavailable")
	t.Setenv("PERSONA_HOME", files)
	if SocketDir(root) != files || DataDir(root) != files {
		t.Fatal("ignored explicit root")
	}
}
