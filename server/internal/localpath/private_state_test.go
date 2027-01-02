package localpath

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// stateEnv points the user state folder (or, with durable false, none at all) and the temp folder at fresh folders.
func stateEnv(t *testing.T, durable bool) (home, tmp string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the user state folder is LocalAppData on Windows")
	}
	tmp = t.TempDir()
	t.Setenv("TMPDIR", tmp)
	if durable {
		home = t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".state"))
	} else {
		t.Setenv("HOME", "")
		t.Setenv("XDG_STATE_HOME", "")
	}
	return home, tmp
}

func wantStateDir(home string) string {
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "Persona", "things")
	default:
		return filepath.Join(home, ".state", "persona", "things")
	}
}

func TestPrivateStateDirIsTheUsersOwn(t *testing.T) {
	home, _ := stateEnv(t, true)
	want := wantStateDir(home)
	dir, ephemeral, err := PrivateStateDirInfo("things")
	if err != nil {
		t.Fatal(err)
	}
	if ephemeral {
		t.Fatal("durable user state folder reported as ephemeral")
	}
	if dir != want {
		t.Fatalf("dir %s, want %s", dir, want)
	}
	st, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v, want 0700", st.Mode())
	}
	if again, err := PrivateStateDir("things"); err != nil || again != dir {
		t.Fatalf("PrivateStateDir = %s (%v), want %s", again, err, dir)
	}
	if runtime.GOOS != "darwin" {
		t.Setenv("XDG_STATE_HOME", "")
		fallback := filepath.Join(home, ".local", "state", "persona", "things")
		dir, ephemeral, err := PrivateStateDirInfo("things")
		if err != nil {
			t.Fatal(err)
		}
		if ephemeral || dir != fallback {
			t.Fatalf("without XDG_STATE_HOME dir = %s ephemeral=%v, want %s durable", dir, ephemeral, fallback)
		}
		st, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o700 {
			t.Fatalf("fallback dir mode %v, want 0700", st.Mode())
		}
	}
}

// A folder others can write to, a file, or a symlink to a folder is refused rather than used.
func TestPrivateStateDirRefusesAnOpenFolderAndSymlink(t *testing.T) {
	home, _ := stateEnv(t, true)
	open := wantStateDir(home)
	if err := os.MkdirAll(open, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	if dir, ephemeral, err := PrivateStateDirInfo("things"); err == nil {
		t.Fatalf("used %s (ephemeral=%v), which others can write to", dir, ephemeral)
	}
	if err := os.RemoveAll(open); err != nil {
		t.Fatal(err)
	}
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, open); err != nil {
		t.Fatal(err)
	}
	if dir, _, err := PrivateStateDirInfo("things"); err == nil {
		t.Fatalf("used %s through a symlink", dir)
	}
	if ents, err := os.ReadDir(elsewhere); err != nil || len(ents) != 0 {
		t.Fatalf("wrote through the symlink: %v (%v)", ents, err)
	}
	if err := os.Remove(open); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(open, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if dir, _, err := PrivateStateDirInfo("things"); err == nil {
		t.Fatalf("used %s, which is not a directory", dir)
	}
}

// A symlink planted at the parent state folder (<state>/persona) is refused before any named child is created inside
// the symlink's target.
func TestPrivateStateDirRefusesSymlinkedParent(t *testing.T) {
	home, _ := stateEnv(t, true)
	base := filepath.Dir(wantStateDir(home))
	if err := os.MkdirAll(filepath.Dir(base), 0o700); err != nil {
		t.Fatal(err)
	}
	theirs := t.TempDir()
	if err := os.Symlink(theirs, base); err != nil {
		t.Fatal(err)
	}
	dir, ephemeral, err := PrivateStateDirInfo("things")
	if err == nil {
		t.Fatalf("used %s (ephemeral=%v) through a symlinked parent", dir, ephemeral)
	}
	if _, statErr := os.Lstat(filepath.Join(theirs, "things")); !os.IsNotExist(statErr) {
		t.Fatalf("created %s through a symlinked parent: %v", filepath.Join(theirs, "things"), statErr)
	}
	if ents, readErr := os.ReadDir(theirs); readErr != nil || len(ents) != 0 {
		t.Fatalf("wrote into the symlink's target: %v (%v)", ents, readErr)
	}
}

// Without a user state folder the state goes to a folder of this process's own in the temp folder and says so, never
// to a fixed name another user could have made first, and never to the same temp folder as the cache fallback.
func TestPrivateStateDirFallbackIsThisProcesssAndEphemeral(t *testing.T) {
	_, tmp := stateEnv(t, false)
	for _, planted := range []string{
		filepath.Join(tmp, "persona-things"),
		filepath.Join(tmp, "persona-state-things"),
	} {
		if err := os.Mkdir(planted, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(planted, 0o777); err != nil {
			t.Fatal(err)
		}
	}
	dir, ephemeral, err := PrivateStateDirInfo("things")
	if err != nil {
		t.Fatal(err)
	}
	if !ephemeral {
		t.Fatal("temp fallback reported as durable")
	}
	if filepath.Dir(dir) != tmp || !strings.HasPrefix(filepath.Base(dir), "persona-state-things-") {
		t.Fatalf("fallback dir %s, want a fresh persona-state-things-* one in %s", dir, tmp)
	}
	st, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o700 {
		t.Fatalf("fallback dir mode %v, want 0700", st.Mode())
	}
	if again, ephemeral, err := PrivateStateDirInfo("things"); err != nil || again != dir || !ephemeral {
		t.Fatalf("second call = %s ephemeral=%v (%v), want the same %s ephemeral", again, ephemeral, err, dir)
	}
	if viaDir, err := PrivateStateDir("things"); err != nil || viaDir != dir {
		t.Fatalf("PrivateStateDir = %s (%v), want %s", viaDir, err, dir)
	}
	if cacheDir, err := PrivateCacheDir("things"); err != nil {
		t.Fatal(err)
	} else if cacheDir == dir {
		t.Fatalf("ephemeral state and cache share directory %s", dir)
	}
}
