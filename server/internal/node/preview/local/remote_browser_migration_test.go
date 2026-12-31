package local

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"pgregory.net/rapid"
)

// remoteStateEnv points the user state, cache and temp folders at fresh folders for the remote browser tests. It
// returns the cache app root (<cache>/persona) and the state app root (<state>/persona).
func remoteStateEnv(t *testing.T) (cacheRoot, stateRoot string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the user state folder is LocalAppData on Windows")
	}
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	stateHome := filepath.Join(home, ".state")
	t.Setenv("XDG_STATE_HOME", stateHome)
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	switch runtime.GOOS {
	case "darwin":
		stateRoot = filepath.Join(home, "Library", "Application Support", "Persona")
	default:
		stateRoot = filepath.Join(stateHome, "persona")
	}
	return filepath.Join(cache, "persona"), stateRoot
}

func writeProfileFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readProfileFile(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func TestRemoteProfileMigrationMovesLegacyCacheProfileOnce(t *testing.T) {
	cacheRoot, stateRoot := remoteStateEnv(t)
	legacyBase := filepath.Join(cacheRoot, "remote-browser")
	legacyStrict := filepath.Join(legacyBase, "strict")
	legacyPrivate := filepath.Join(legacyBase, "private-allowed")
	writeProfileFile(t, filepath.Join(legacyStrict, "Default"), "Cookies", "strict-cookie")
	writeProfileFile(t, legacyStrict, "Preferences", "strict-prefs")
	writeProfileFile(t, legacyPrivate, "Preferences", "private-prefs")

	base := filepath.Join(stateRoot, "remote-browser")
	wantStrict := filepath.Join(base, "strict")
	wantPrivate := filepath.Join(base, "private-allowed")
	if dir, err := remoteProfileDir(false); err != nil || dir != wantStrict {
		t.Fatalf("strict remote profile at %q (%v), want %q", dir, err, wantStrict)
	}
	if got := readProfileFile(t, wantStrict, "Preferences"); got != "strict-prefs" {
		t.Fatalf("migrated strict Preferences = %q", got)
	}
	if got := readProfileFile(t, filepath.Join(wantStrict, "Default"), "Cookies"); got != "strict-cookie" {
		t.Fatalf("migrated strict Cookies = %q", got)
	}
	if st, err := os.Stat(wantStrict); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("migrated strict mode %v (%v), want 0700", st, err)
	}
	if exists(legacyStrict) {
		t.Fatal("legacy strict profile still exists after migration")
	}
	if !exists(legacyPrivate) || readProfileFile(t, legacyPrivate, "Preferences") != "private-prefs" {
		t.Fatal("migrating strict touched the legacy private-allowed profile")
	}
	if exists(wantPrivate) {
		t.Fatal("migrating strict created the durable private-allowed profile")
	}
	info, err := remoteProfileFor(false)
	if err != nil || info.Dir != wantStrict || info.Ephemeral {
		t.Fatalf("remoteProfileFor(false) = %#v (%v), want durable %q", info, err, wantStrict)
	}
	if again, err := remoteProfileDir(false); err != nil || again != wantStrict {
		t.Fatalf("second open at %q (%v), want %q", again, err, wantStrict)
	}

	if dir, err := remoteProfileDir(true); err != nil || dir != wantPrivate {
		t.Fatalf("private-allowed remote profile at %q (%v), want %q", dir, err, wantPrivate)
	}
	if got := readProfileFile(t, wantPrivate, "Preferences"); got != "private-prefs" {
		t.Fatalf("migrated private-allowed Preferences = %q", got)
	}
	if exists(filepath.Join(wantPrivate, "Default")) {
		t.Fatal("private-allowed profile received strict profile content")
	}
	if exists(filepath.Join(wantStrict, "Default", "Cookies")) != true {
		t.Fatal("strict profile lost its migrated content")
	}
	if exists(legacyPrivate) {
		t.Fatal("legacy private-allowed profile still exists after migration")
	}
	if exists(filepath.Join(cacheRoot, "preview-browser")) {
		t.Fatal("migration created a dev preview browser profile")
	}
}

func TestRemoteProfileMigrationLeavesExistingDurableTargetUntouched(t *testing.T) {
	cacheRoot, stateRoot := remoteStateEnv(t)
	legacy := filepath.Join(cacheRoot, "remote-browser", "strict")
	writeProfileFile(t, legacy, "old.txt", "legacy")
	durable := filepath.Join(stateRoot, "remote-browser", "strict")
	writeProfileFile(t, durable, "new.txt", "durable")

	if dir, err := remoteProfileDir(false); err != nil || dir != durable {
		t.Fatalf("remote profile at %q (%v), want %q", dir, err, durable)
	}
	if got := readProfileFile(t, durable, "new.txt"); got != "durable" {
		t.Fatalf("durable target new.txt = %q", got)
	}
	if exists(filepath.Join(durable, "old.txt")) {
		t.Fatal("legacy content merged into an existing durable target")
	}
	if !exists(legacy) || readProfileFile(t, legacy, "old.txt") != "legacy" {
		t.Fatal("existing durable target caused the legacy profile to be moved or changed")
	}
}

func TestRemoteProfileMigrationWaitsForChromiumLockFiles(t *testing.T) {
	host, err := os.Hostname()
	if err != nil || host == "" {
		t.Fatal("hostname is unavailable")
	}
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, legacy string) func()
	}{
		{
			name: "SingletonLock",
			setup: func(t *testing.T, legacy string) func() {
				lockPath := filepath.Join(legacy, "SingletonLock")
				if err := os.Symlink(fmt.Sprintf("%s-%d", host, os.Getpid()), lockPath); err != nil {
					t.Fatal(err)
				}
				return func() { _ = os.Remove(lockPath) }
			},
		},
		{
			name: "SingletonSocket",
			setup: func(t *testing.T, legacy string) func() {
				sockPath := filepath.Join(t.TempDir(), "s.sock")
				ln, err := net.Listen("unix", sockPath)
				if err != nil {
					t.Fatal(err)
				}
				lockPath := filepath.Join(legacy, "SingletonSocket")
				if err := os.Symlink(sockPath, lockPath); err != nil {
					_ = ln.Close()
					t.Fatal(err)
				}
				return func() {
					_ = ln.Close()
					_ = os.Remove(lockPath)
					_ = os.Remove(sockPath)
				}
			},
		},
		{
			name: "SingletonCookie",
			setup: func(t *testing.T, legacy string) func() {
				lockPath := filepath.Join(legacy, "SingletonLock")
				if err := os.Symlink(fmt.Sprintf("%s-%d", host, os.Getpid()), lockPath); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(legacy, "SingletonCookie"), []byte("cookie"), 0o600); err != nil {
					t.Fatal(err)
				}
				return func() {
					_ = os.Remove(lockPath)
					_ = os.Remove(filepath.Join(legacy, "SingletonCookie"))
				}
			},
		},
		{
			name: "lockfile",
			setup: func(t *testing.T, legacy string) func() {
				lockPath := filepath.Join(legacy, "lockfile")
				if err := os.WriteFile(lockPath, []byte(fmt.Sprintf("%d", os.Getpid())), 0o600); err != nil {
					t.Fatal(err)
				}
				return func() { _ = os.Remove(lockPath) }
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cacheRoot, stateRoot := remoteStateEnv(t)
			legacy := filepath.Join(cacheRoot, "remote-browser", "strict")
			writeProfileFile(t, legacy, "Cookies", "legacy-cookie")
			cleanup := tc.setup(t, legacy)
			defer cleanup()

			durable := filepath.Join(stateRoot, "remote-browser", "strict")
			if dir, err := remoteProfileDir(false); err == nil {
				t.Fatalf("remote profile at %q while legacy profile locked, want error", dir)
			} else if !errors.Is(err, errLegacyRemoteProfileLocked) {
				t.Fatalf("locked legacy error = %v, want errLegacyRemoteProfileLocked", err)
			}
			if _, statErr := os.Lstat(durable); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("durable target %s was created before migration: %v", durable, statErr)
			}
			if got := readProfileFile(t, legacy, "Cookies"); got != "legacy-cookie" {
				t.Fatalf("legacy Cookies = %q after deferred migration", got)
			}

			// The old browser exits and its lock is gone: reopening migrates the legacy sign-in state once.
			cleanup()
			got, err := remoteProfileDir(false)
			if err != nil || got != durable {
				t.Fatalf("remote profile after unlock at %q (%v), want %q", got, err, durable)
			}
			if data := readProfileFile(t, durable, "Cookies"); data != "legacy-cookie" {
				t.Fatalf("migrated Cookies = %q", data)
			}
			if exists(legacy) {
				t.Fatal("legacy profile still exists after unlocked migration")
			}
		})
	}
}

// Locks whose owner cannot be proven gone (another host, malformed target, unknown lockfile content or a
// standalone SingletonCookie without companion locks) stay conservatively blocking, so migration never moves a
// profile out from under a browser it cannot check.
func TestRemoteProfileMigrationKeepsUnprovableLocks(t *testing.T) {
	host, err := os.Hostname()
	if err != nil || host == "" {
		t.Fatal("hostname is unavailable")
	}
	for _, tc := range []struct {
		name      string
		preserved string
		setup     func(t *testing.T, legacy string)
	}{
		{
			name: "cross-host SingletonLock",
			setup: func(t *testing.T, legacy string) {
				if err := os.Symlink(fmt.Sprintf("%s-other-%d", host, os.Getpid()), filepath.Join(legacy, "SingletonLock")); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "malformed SingletonLock",
			setup: func(t *testing.T, legacy string) {
				if err := os.Symlink("not-a-host-pid", filepath.Join(legacy, "SingletonLock")); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "unknown lockfile format",
			setup: func(t *testing.T, legacy string) {
				if err := os.WriteFile(filepath.Join(legacy, "lockfile"), []byte("lock"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name:      "standalone SingletonCookie",
			preserved: "SingletonCookie",
			setup: func(t *testing.T, legacy string) {
				if err := os.WriteFile(filepath.Join(legacy, "SingletonCookie"), []byte("cookie"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cacheRoot, stateRoot := remoteStateEnv(t)
			legacy := filepath.Join(cacheRoot, "remote-browser", "strict")
			writeProfileFile(t, legacy, "Cookies", "legacy-cookie")
			tc.setup(t, legacy)
			durable := filepath.Join(stateRoot, "remote-browser", "strict")
			if dir, err := remoteProfileDir(false); err == nil {
				t.Fatalf("remote profile at %q while lock is unprovable, want error", dir)
			} else if !errors.Is(err, errLegacyRemoteProfileLocked) {
				t.Fatalf("unprovable lock error = %v, want errLegacyRemoteProfileLocked", err)
			}
			if _, statErr := os.Lstat(durable); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("durable target %s was created while lock is unprovable: %v", durable, statErr)
			}
			if got := readProfileFile(t, legacy, "Cookies"); got != "legacy-cookie" {
				t.Fatalf("legacy Cookies = %q after blocked migration", got)
			}
			if tc.preserved != "" && !exists(filepath.Join(legacy, tc.preserved)) {
				t.Fatalf("unprovable lock %s disappeared while blocking migration", tc.preserved)
			}

			// Removing the lock by hand lets the next open migrate the preserved profile.
			for _, name := range remoteLockFiles {
				_ = os.Remove(filepath.Join(legacy, name))
			}
			got, err := remoteProfileDir(false)
			if err != nil || got != durable {
				t.Fatalf("remote profile after clearing unprovable lock = %q (%v), want %q", got, err, durable)
			}
			if data := readProfileFile(t, durable, "Cookies"); data != "legacy-cookie" {
				t.Fatalf("migrated Cookies after clearing unprovable lock = %q", data)
			}
			if exists(legacy) {
				t.Fatal("legacy profile still exists after clearing unprovable lock")
			}
		})
	}
}

// A crash can leave SingletonLock, SingletonSocket, SingletonCookie or lockfile behind without a running browser.
// Migration proves the lock owner is gone, clears the stale entries and moves the profile instead of blocking the
// upgrade forever.
func TestRemoteProfileMigrationCleansStaleChromiumLocks(t *testing.T) {
	host, err := os.Hostname()
	if err != nil || host == "" {
		t.Fatal("hostname is unavailable")
	}
	const deadPID = 1 << 30
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, legacy string) func()
	}{
		{
			name: "stale SingletonLock",
			setup: func(t *testing.T, legacy string) func() {
				lockPath := filepath.Join(legacy, "SingletonLock")
				if err := os.Symlink(fmt.Sprintf("%s-%d", host, deadPID), lockPath); err != nil {
					t.Fatal(err)
				}
				return func() { _ = os.Remove(lockPath) }
			},
		},
		{
			name: "stale SingletonSocket refusing connections",
			setup: func(t *testing.T, legacy string) func() {
				sockPath := filepath.Join(t.TempDir(), "s.sock")
				ln, err := net.Listen("unix", sockPath)
				if err != nil {
					t.Fatal(err)
				}
				ul, ok := ln.(*net.UnixListener)
				if !ok {
					_ = ln.Close()
					t.Fatal("unix listener has unexpected type")
				}
				ul.SetUnlinkOnClose(false)
				if err := ln.Close(); err != nil {
					t.Fatal(err)
				}
				lockPath := filepath.Join(legacy, "SingletonSocket")
				if err := os.Symlink(sockPath, lockPath); err != nil {
					t.Fatal(err)
				}
				return func() {
					_ = os.Remove(lockPath)
					_ = os.Remove(sockPath)
				}
			},
		},
		{
			name: "stale SingletonSocket missing target",
			setup: func(t *testing.T, legacy string) func() {
				lockPath := filepath.Join(legacy, "SingletonSocket")
				if err := os.Symlink(filepath.Join(t.TempDir(), "gone.sock"), lockPath); err != nil {
					t.Fatal(err)
				}
				return func() { _ = os.Remove(lockPath) }
			},
		},
		{
			name: "SingletonCookie with stale SingletonLock",
			setup: func(t *testing.T, legacy string) func() {
				cookiePath := filepath.Join(legacy, "SingletonCookie")
				lockPath := filepath.Join(legacy, "SingletonLock")
				if err := os.WriteFile(cookiePath, []byte("cookie"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(fmt.Sprintf("%s-%d", host, deadPID), lockPath); err != nil {
					t.Fatal(err)
				}
				return func() {
					_ = os.Remove(cookiePath)
					_ = os.Remove(lockPath)
				}
			},
		},
		{
			name: "SingletonCookie with stale SingletonSocket",
			setup: func(t *testing.T, legacy string) func() {
				cookiePath := filepath.Join(legacy, "SingletonCookie")
				socketPath := filepath.Join(legacy, "SingletonSocket")
				if err := os.WriteFile(cookiePath, []byte("cookie"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(t.TempDir(), "gone.sock"), socketPath); err != nil {
					t.Fatal(err)
				}
				return func() {
					_ = os.Remove(cookiePath)
					_ = os.Remove(socketPath)
				}
			},
		},
		{
			name: "stale lockfile",
			setup: func(t *testing.T, legacy string) func() {
				if err := os.WriteFile(filepath.Join(legacy, "lockfile"), []byte(fmt.Sprintf("%d", deadPID)), 0o600); err != nil {
					t.Fatal(err)
				}
				return func() { _ = os.Remove(filepath.Join(legacy, "lockfile")) }
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cacheRoot, stateRoot := remoteStateEnv(t)
			legacy := filepath.Join(cacheRoot, "remote-browser", "strict")
			writeProfileFile(t, legacy, "Cookies", "legacy-cookie")
			cleanup := tc.setup(t, legacy)
			defer cleanup()

			durable := filepath.Join(stateRoot, "remote-browser", "strict")
			got, err := remoteProfileDir(false)
			if err != nil || got != durable {
				t.Fatalf("remote profile at %q (%v), want %q after stale lock cleanup", got, err, durable)
			}
			if data := readProfileFile(t, durable, "Cookies"); data != "legacy-cookie" {
				t.Fatalf("migrated Cookies = %q", data)
			}
			if exists(legacy) {
				t.Fatal("legacy profile still exists after stale lock migration")
			}
			for _, name := range remoteLockFiles {
				if exists(filepath.Join(durable, name)) {
					t.Fatalf("stale lock %s was migrated into the durable profile", name)
				}
			}
		})
	}
}

func TestRemoteProfileMigrationRefusesInvalidLegacySource(t *testing.T) {
	t.Run("symlink legacy policy", func(t *testing.T) {
		cacheRoot, stateRoot := remoteStateEnv(t)
		legacyBase := filepath.Join(cacheRoot, "remote-browser")
		if err := os.MkdirAll(legacyBase, 0o700); err != nil {
			t.Fatal(err)
		}
		theirs := t.TempDir()
		writeProfileFile(t, theirs, "Cookies", "theirs")
		legacyStrict := filepath.Join(legacyBase, "strict")
		if err := os.Symlink(theirs, legacyStrict); err != nil {
			t.Fatal(err)
		}
		durable := filepath.Join(stateRoot, "remote-browser", "strict")
		if dir, err := remoteProfileDir(false); err != nil || dir != durable {
			t.Fatalf("remote profile at %q (%v), want %q", dir, err, durable)
		}
		if exists(filepath.Join(durable, "Cookies")) {
			t.Fatal("copied content through a symlinked legacy source")
		}
		if got := readProfileFile(t, theirs, "Cookies"); got != "theirs" {
			t.Fatalf("symlink target Cookies = %q", got)
		}
		if st, err := os.Lstat(legacyStrict); err != nil || st.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("legacy strict symlink changed: %v (%v)", st, err)
		}
		legacyPrivate := filepath.Join(legacyBase, "private-allowed")
		writeProfileFile(t, legacyPrivate, "Preferences", "private")
		durablePrivate := filepath.Join(stateRoot, "remote-browser", "private-allowed")
		if dir, err := remoteProfileDir(true); err != nil || dir != durablePrivate {
			t.Fatalf("private-allowed profile at %q (%v), want %q", dir, err, durablePrivate)
		}
		if got := readProfileFile(t, durablePrivate, "Preferences"); got != "private" {
			t.Fatalf("valid private-allowed profile did not migrate beside a symlinked strict profile: %q", got)
		}
	})

	t.Run("loose mode legacy policy", func(t *testing.T) {
		cacheRoot, stateRoot := remoteStateEnv(t)
		legacy := filepath.Join(cacheRoot, "remote-browser", "strict")
		writeProfileFile(t, legacy, "Cookies", "loose")
		if err := os.Chmod(legacy, 0o755); err != nil {
			t.Fatal(err)
		}
		durable := filepath.Join(stateRoot, "remote-browser", "strict")
		if dir, err := remoteProfileDir(false); err != nil || dir != durable {
			t.Fatalf("remote profile at %q (%v), want %q", dir, err, durable)
		}
		if exists(filepath.Join(durable, "Cookies")) {
			t.Fatal("migrated a legacy profile open to other users")
		}
		if !exists(legacy) || readProfileFile(t, legacy, "Cookies") != "loose" {
			t.Fatal("loose legacy profile was changed")
		}
		if st, err := os.Lstat(legacy); err != nil || st.Mode().Perm() != 0o755 {
			t.Fatalf("loose legacy mode %v (%v), want untouched 0755", st, err)
		}
	})
}

func TestRemoteProfileEphemeralWithoutStateHome(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the user state folder is LocalAppData on Windows")
	}
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	legacyBase, legacyOK := legacyRemoteProfileBase()
	if legacyOK {
		writeProfileFile(t, filepath.Join(legacyBase, "strict"), "Cookies", "legacy-cookie")
	}
	info, err := remoteProfileFor(false)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Ephemeral {
		t.Fatal("profile without a durable user state folder reported as durable")
	}
	base := filepath.Dir(info.Dir)
	if filepath.Dir(base) != tmp || !strings.HasPrefix(filepath.Base(base), "persona-state-remote-browser-") {
		t.Fatalf("ephemeral profile %s, want a fresh persona-state-remote-browser-* folder in %s", info.Dir, tmp)
	}
	if st, err := os.Stat(info.Dir); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("ephemeral profile mode %v (%v), want 0700", st, err)
	}
	if exists(filepath.Join(info.Dir, "Cookies")) {
		t.Fatal("migrated legacy profile into an ephemeral folder")
	}
	if legacyOK {
		if got := readProfileFile(t, filepath.Join(legacyBase, "strict"), "Cookies"); got != "legacy-cookie" {
			t.Fatalf("ephemeral open consumed legacy Cookies: %q", got)
		}
	}
	again, err := remoteProfileFor(false)
	if err != nil || again.Dir != info.Dir || !again.Ephemeral {
		t.Fatalf("second ephemeral open = %#v (%v), want same %q ephemeral", again, err, info.Dir)
	}
	privateInfo, err := remoteProfileFor(true)
	if err != nil || !privateInfo.Ephemeral || privateInfo.Dir == info.Dir {
		t.Fatalf("private-allowed ephemeral profile = %#v (%v), want separate ephemeral profile", privateInfo, err)
	}
	if filepath.Dir(privateInfo.Dir) != filepath.Dir(info.Dir) {
		t.Fatalf("ephemeral policies use different parents: %s and %s", info.Dir, privateInfo.Dir)
	}
}

func TestRemoteProfileMigrationCopiesAcrossDevices(t *testing.T) {
	cacheRoot, stateRoot := remoteStateEnv(t)
	legacy := filepath.Join(cacheRoot, "remote-browser", "strict")
	writeProfileFile(t, filepath.Join(legacy, "Default"), "Cookies", "copied-cookie")
	if err := os.Symlink("Cookies", filepath.Join(legacy, "Default", "Link")); err != nil {
		t.Fatal(err)
	}
	durableBase := filepath.Join(stateRoot, "remote-browser")
	durable := filepath.Join(durableBase, "strict")
	backup := remoteRenameDir
	t.Cleanup(func() { remoteRenameDir = backup })
	calls := 0
	var tmpSibling string
	remoteRenameDir = func(old, new string) error {
		calls++
		if calls == 1 {
			if old != legacy || new != durable {
				return fmt.Errorf("first rename %s -> %s, want legacy profile to durable target", old, new)
			}
			return &os.LinkError{Op: "rename", Old: old, New: new, Err: syscall.EXDEV}
		}
		if filepath.Dir(old) != durableBase || filepath.Dir(new) != durableBase {
			return fmt.Errorf("cross-device copy temp %s is not a sibling of %s", old, new)
		}
		st, err := os.Lstat(old)
		if err != nil || !st.IsDir() || st.Mode().Perm() != 0o700 {
			return fmt.Errorf("cross-device copy temp %s mode %v (%v), want 0700 directory", old, st, err)
		}
		if data, err := os.ReadFile(filepath.Join(old, "Default", "Cookies")); err != nil || string(data) != "copied-cookie" {
			return fmt.Errorf("cross-device copy temp missing cookies: %q (%v)", data, err)
		}
		if !exists(legacy) {
			return errors.New("legacy source removed before the durable target was in place")
		}
		if _, err := os.Lstat(filepath.Join(old, "Default", "Link")); err != nil {
			return fmt.Errorf("cross-device copy lost internal symlink: %v", err)
		}
		tmpSibling = old
		return os.Rename(old, new)
	}
	got, err := remoteProfileDir(false)
	if err != nil || got != durable {
		t.Fatalf("remote profile at %q (%v), want %q", got, err, durable)
	}
	if calls != 2 {
		t.Fatalf("rename calls = %d, want 2", calls)
	}
	if tmpSibling == "" || filepath.Dir(tmpSibling) != durableBase {
		t.Fatalf("cross-device temp sibling = %q, want under %s", tmpSibling, durableBase)
	}
	if data := readProfileFile(t, filepath.Join(durable, "Default"), "Cookies"); data != "copied-cookie" {
		t.Fatalf("migrated cookies = %q", data)
	}
	link, err := os.Readlink(filepath.Join(durable, "Default", "Link"))
	if err != nil || link != "Cookies" {
		t.Fatalf("migrated symlink = %q (%v), want Cookies", link, err)
	}
	if exists(legacy) {
		t.Fatal("legacy source still exists after cross-device migration")
	}
	entries, err := os.ReadDir(durableBase)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "strict" {
		t.Fatalf("durable base entries after migration = %v, want only strict", entries)
	}
}

func TestRemoteProfileMigrationFailureLeavesNoPartialTarget(t *testing.T) {
	cacheRoot, stateRoot := remoteStateEnv(t)
	legacy := filepath.Join(cacheRoot, "remote-browser", "strict")
	writeProfileFile(t, legacy, "Cookies", "legacy-cookie")
	backup := remoteRenameDir
	t.Cleanup(func() { remoteRenameDir = backup })
	calls := 0
	remoteRenameDir = func(old, new string) error {
		calls++
		if calls == 1 {
			return &os.LinkError{Op: "rename", Old: old, New: new, Err: syscall.EXDEV}
		}
		return errors.New("injected rename failure")
	}
	if dir, err := remoteProfileDir(false); err == nil {
		t.Fatalf("migration failure returned profile %q, want error", dir)
	}
	durableBase := filepath.Join(stateRoot, "remote-browser")
	entries, err := os.ReadDir(durableBase)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("durable base entries after failed migration = %v, want none", entries)
	}
	if got := readProfileFile(t, legacy, "Cookies"); got != "legacy-cookie" {
		t.Fatalf("legacy Cookies = %q after failed migration", got)
	}
}

func TestRemoteProfileMigrationLeavesPreviewBrowserUntouched(t *testing.T) {
	cacheRoot, stateRoot := remoteStateEnv(t)
	preview := filepath.Join(cacheRoot, "preview-browser")
	writeProfileFile(t, preview, "Preferences", "dev-preview")
	legacy := filepath.Join(cacheRoot, "remote-browser", "strict")
	writeProfileFile(t, legacy, "Preferences", "remote-strict")

	durable := filepath.Join(stateRoot, "remote-browser", "strict")
	if dir, err := remoteProfileDir(false); err != nil || dir != durable {
		t.Fatalf("remote profile at %q (%v), want %q", dir, err, durable)
	}
	if got := readProfileFile(t, preview, "Preferences"); got != "dev-preview" {
		t.Fatalf("preview browser Preferences = %q, want untouched", got)
	}
	if exists(filepath.Join(stateRoot, "preview-browser")) {
		t.Fatal("migration created a preview browser profile in the state folder")
	}
	if got := readProfileFile(t, durable, "Preferences"); got != "remote-strict" {
		t.Fatalf("remote profile Preferences = %q, want only the migrated remote profile", got)
	}
}

// A symlinked TMPDIR (macOS /tmp -> /private/tmp) must not reject the ephemeral profile: only the profile's own
// folders are Lstat-checked, not the system temp parent.
func TestRemoteProfileEphemeralAllowsSymlinkedTmpDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the user state folder is LocalAppData on Windows")
	}
	realTmp := t.TempDir()
	linkParent := t.TempDir()
	linkTmp := filepath.Join(linkParent, "tmp-link")
	if err := os.Symlink(realTmp, linkTmp); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", linkTmp)
	t.Setenv("HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	info, err := remoteProfileFor(false)
	if err != nil {
		t.Fatalf("ephemeral profile with symlinked TMPDIR: %v", err)
	}
	if !info.Ephemeral {
		t.Fatal("profile without HOME reported as durable")
	}
	if filepath.Dir(filepath.Dir(info.Dir)) != linkTmp {
		t.Fatalf("ephemeral profile %s, want under temp link %s", info.Dir, linkTmp)
	}
	st, err := os.Stat(info.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o700 {
		t.Fatalf("ephemeral profile mode %v, want 0700", st.Mode())
	}
	canonicalBase, err := filepath.EvalSymlinks(filepath.Dir(info.Dir))
	if err != nil {
		t.Fatal(err)
	}
	wantTmp, err := filepath.EvalSymlinks(realTmp)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(canonicalBase) != wantTmp {
		t.Fatalf("ephemeral profile base %s resolves outside %s", canonicalBase, wantTmp)
	}
}

// A legacy profile with a read-only (0500) subdirectory copies through the cross-device path: children are created
// while the copied directory is still 0700, and its original mode is restored after recursion.
func TestRemoteProfileMigrationCopiesReadOnlySubdirectory(t *testing.T) {
	cacheRoot, stateRoot := remoteStateEnv(t)
	legacy := filepath.Join(cacheRoot, "remote-browser", "strict")
	legacyReadOnly := filepath.Join(legacy, "ReadOnly")
	writeProfileFile(t, legacyReadOnly, "Data", "readonly-data")
	if err := os.Chmod(legacyReadOnly, 0o500); err != nil {
		t.Fatal(err)
	}
	durable := filepath.Join(stateRoot, "remote-browser", "strict")
	durableReadOnly := filepath.Join(durable, "ReadOnly")
	t.Cleanup(func() {
		_ = os.Chmod(durableReadOnly, 0o700)
	})
	backup := remoteRenameDir
	t.Cleanup(func() { remoteRenameDir = backup })
	remoteRenameDir = func(old, new string) error {
		if old == legacy && new == durable {
			return &os.LinkError{Op: "rename", Old: old, New: new, Err: syscall.EXDEV}
		}
		return os.Rename(old, new)
	}
	got, err := remoteProfileDir(false)
	if err != nil || got != durable {
		t.Fatalf("remote profile at %q (%v), want %q", got, err, durable)
	}
	if _, err := os.Lstat(legacy); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy source %s still exists after migration (Lstat error %v)", legacy, err)
	}
	if data := readProfileFile(t, durableReadOnly, "Data"); data != "readonly-data" {
		t.Fatalf("copied read-only subdirectory Data = %q", data)
	}
	st, err := os.Stat(durableReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o500 {
		t.Fatalf("copied read-only subdirectory mode %v, want 0500", st.Mode().Perm())
	}
}

// A copy failure after a read-only subdirectory was already copied must clean up the temp sibling completely, with
// no leftover .migrating-* directory, and leave the legacy source untouched.
func TestRemoteProfileMigrationCopyFailureCleansTempSibling(t *testing.T) {
	cacheRoot, stateRoot := remoteStateEnv(t)
	legacy := filepath.Join(cacheRoot, "remote-browser", "strict")
	legacyReadOnly := filepath.Join(legacy, "A-ReadOnly")
	writeProfileFile(t, legacyReadOnly, "Data", "readonly-data")
	if err := os.Chmod(legacyReadOnly, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(legacyReadOnly, 0o700)
	})
	writeProfileFile(t, legacy, "ZZ-Fail", "fail-copy")
	durable := filepath.Join(stateRoot, "remote-browser", "strict")
	backupRename := remoteRenameDir
	t.Cleanup(func() { remoteRenameDir = backupRename })
	remoteRenameDir = func(old, new string) error {
		if old == legacy && new == durable {
			return &os.LinkError{Op: "rename", Old: old, New: new, Err: syscall.EXDEV}
		}
		return os.Rename(old, new)
	}
	backupCopy := copyProfileFileFn
	t.Cleanup(func() { copyProfileFileFn = backupCopy })
	copyProfileFileFn = func(from, to string, perm os.FileMode) error {
		if filepath.Base(from) == "ZZ-Fail" {
			return errors.New("injected copy failure")
		}
		return backupCopy(from, to, perm)
	}
	if dir, err := remoteProfileDir(false); err == nil {
		t.Fatalf("migration copy failure returned profile %q, want error", dir)
	}
	durableBase := filepath.Join(stateRoot, "remote-browser")
	entries, err := os.ReadDir(durableBase)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".migrating-") {
			t.Fatalf("leftover migration temp entry %q after copy failure", entry.Name())
		}
	}
	if len(entries) != 0 {
		t.Fatalf("durable base entries after copy failure = %v, want none", entries)
	}
	if got := readProfileFile(t, legacyReadOnly, "Data"); got != "readonly-data" {
		t.Fatalf("legacy read-only Data = %q after failed migration", got)
	}
}

type rapidRemoteMigrationCase struct {
	Legacy         string
	Target         string
	Lock           string
	Move           string
	RetryAfterOpen bool
	LegacyCookie   string
	DurableCookie  string
	RaceCookie     string
}

func rapidLockIsLive(kind string) bool {
	switch kind {
	case "live-lock", "live-socket", "live-lockfile", "unknown-lockfile", "malformed-lock", "standalone-cookie":
		return true
	default:
		return false
	}
}

func rapidWriteFileRT(rt *rapid.T, dir, name, content string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600)
}

func rapidMustWriteFile(rt *rapid.T, dir, name, content string) {
	rt.Helper()
	if err := rapidWriteFileRT(rt, dir, name, content); err != nil {
		rt.Fatalf("write profile file %s/%s: %v", dir, name, err)
	}
}

func rapidReadFileRT(rt *rapid.T, dir, name string) (string, bool) {
	rt.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	if err != nil {
		rt.Fatalf("read profile file %s/%s: %v", dir, name, err)
	}
	return string(data), true
}

func rapidAssertNoMigratingEntries(rt *rapid.T, durableBase string) {
	rt.Helper()
	entries, err := os.ReadDir(durableBase)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		rt.Fatalf("read durable base %s: %v", durableBase, err)
	}
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".migrating-") {
			rt.Fatalf("leftover migration temp entry %q", entry.Name())
		}
		if entry.Name() != "strict" {
			rt.Fatalf("unexpected durable base entry %q", entry.Name())
		}
	}
}

func rapidAssertLegacyUnchanged(rt *rapid.T, legacyKind, legacy, theirs, cookie string) {
	rt.Helper()
	switch legacyKind {
	case "absent":
		if exists(legacy) {
			rt.Fatalf("legacy profile appeared for absent initial state")
		}
	case "symlink":
		st, err := os.Lstat(legacy)
		if err != nil || st.Mode()&os.ModeSymlink == 0 {
			rt.Fatalf("legacy symlink changed: %v (%v)", st, err)
		}
		if got, ok := rapidReadFileRT(rt, theirs, "Cookies"); !ok || got != "theirs-cookie" {
			rt.Fatalf("symlink target Cookies = %q (%v), want theirs-cookie", got, ok)
		}
	case "loose":
		st, err := os.Lstat(legacy)
		if err != nil || !st.IsDir() || st.Mode().Perm() != 0o755 {
			rt.Fatalf("loose legacy mode %v (%v), want 0755", st, err)
		}
		if got, ok := rapidReadFileRT(rt, legacy, "Cookies"); !ok || got != cookie {
			rt.Fatalf("loose legacy Cookies = %q (%v), want %q", got, ok, cookie)
		}
	case "valid":
		if got, ok := rapidReadFileRT(rt, legacy, "Cookies"); !ok || got != cookie {
			rt.Fatalf("valid legacy Cookies = %q (%v), want %q", got, ok, cookie)
		}
	}
}

func TestRemoteProfileMigrationRapidStateTransitions(t *testing.T) {
	sockBase, err := os.MkdirTemp("", "persona-lock-sockets-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockBase)
	cacheRoot, stateRoot := remoteStateEnv(t)
	host, err := os.Hostname()
	if err != nil || host == "" {
		t.Fatal("hostname is unavailable")
	}
	backupRename := remoteRenameDir
	backupCopy := copyProfileFileFn
	backupLog := remoteMigrateLog
	t.Cleanup(func() {
		remoteRenameDir = backupRename
		copyProfileFileFn = backupCopy
		remoteMigrateLog = backupLog
	})
	const deadPID = 1 << 30

	rapid.Check(t, func(rt *rapid.T) {
		legacyKind := rapid.SampledFrom([]string{"absent", "valid", "symlink", "loose"}).Draw(rt, "legacy")
		targetKind := rapid.SampledFrom([]string{"absent", "existing"}).Draw(rt, "target")
		lockKind := "none"
		if legacyKind == "valid" {
			lockKind = rapid.SampledFrom([]string{
				"none", "live-lock", "live-socket", "live-lockfile",
				"stale-lock", "stale-socket", "stale-lockfile",
				"standalone-cookie", "cookie-stale-lock", "cookie-stale-socket",
				"unknown-lockfile", "malformed-lock",
			}).Draw(rt, "lock")
		}
		moveKind := rapid.SampledFrom([]string{"same", "exdev", "copy-fail", "rename-fail", "race-copy", "race-rename"}).Draw(rt, "move")
		tc := rapidRemoteMigrationCase{
			Legacy:        legacyKind,
			Target:        targetKind,
			Lock:          lockKind,
			Move:          moveKind,
			LegacyCookie:  rapid.StringMatching(`[a-z0-9]{1,12}`).Draw(rt, "legacy_cookie"),
			DurableCookie: rapid.StringMatching(`[a-z0-9]{1,12}`).Draw(rt, "durable_cookie"),
			RaceCookie:    rapid.StringMatching(`[a-z0-9]{1,12}`).Draw(rt, "race_cookie"),
		}
		if legacyKind == "valid" && targetKind == "absent" && rapidLockIsLive(lockKind) {
			tc.RetryAfterOpen = rapid.Bool().Draw(rt, "retry_after_open")
		}
		fail := func(format string, args ...any) {
			rt.Fatalf("case %+v: %s", tc, fmt.Sprintf(format, args...))
		}

		if err := removeProfileTree(cacheRoot); err != nil {
			fail("reset cache root: %v", err)
		}
		if err := removeProfileTree(stateRoot); err != nil {
			fail("reset state root: %v", err)
		}
		remoteRenameDir = os.Rename
		copyProfileFileFn = copyProfileFile
		remoteMigrateLog = func(string, ...any) {}

		theirs := filepath.Join(cacheRoot, "theirs")
		legacyBase := filepath.Join(cacheRoot, "remote-browser")
		legacy := filepath.Join(legacyBase, "strict")
		durableBase := filepath.Join(stateRoot, "remote-browser")
		durable := filepath.Join(durableBase, "strict")

		if targetKind == "existing" {
			rapidMustWriteFile(rt, durable, "Cookies", tc.DurableCookie)
		}
		switch legacyKind {
		case "valid":
			rapidMustWriteFile(rt, legacy, "Cookies", tc.LegacyCookie)
			rapidMustWriteFile(rt, filepath.Join(legacy, "Default"), "Preferences", "prefs-"+tc.LegacyCookie)
			rapidMustWriteFile(rt, legacy, "Fail", "fail-"+tc.LegacyCookie)
		case "symlink":
			rapidMustWriteFile(rt, theirs, "Cookies", "theirs-cookie")
			if err := os.MkdirAll(legacyBase, 0o700); err != nil {
				fail("create legacy base: %v", err)
			}
			if err := os.Symlink(theirs, legacy); err != nil {
				fail("create legacy symlink: %v", err)
			}
		case "loose":
			rapidMustWriteFile(rt, legacy, "Cookies", tc.LegacyCookie)
			if err := os.Chmod(legacy, 0o755); err != nil {
				fail("chmod loose legacy: %v", err)
			}
		}

		var listener net.Listener
		var listenerSock string
		defer func() {
			if listener != nil {
				_ = listener.Close()
				_ = os.Remove(listenerSock)
			}
			remoteRenameDir = os.Rename
			copyProfileFileFn = copyProfileFile
		}()
		if legacyKind == "valid" {
			switch lockKind {
			case "live-lock":
				if err := os.Symlink(fmt.Sprintf("%s-%d", host, os.Getpid()), filepath.Join(legacy, "SingletonLock")); err != nil {
					fail("create live SingletonLock: %v", err)
				}
			case "live-socket":
				listenerSock = filepath.Join(sockBase, "live.sock")
				_ = os.Remove(listenerSock)
				ln, err := net.Listen("unix", listenerSock)
				if err != nil {
					fail("listen live singleton socket: %v", err)
				}
				listener = ln
				if err := os.Symlink(listenerSock, filepath.Join(legacy, "SingletonSocket")); err != nil {
					fail("link live SingletonSocket: %v", err)
				}
			case "live-lockfile":
				if err := os.WriteFile(filepath.Join(legacy, "lockfile"), []byte(fmt.Sprintf("%d", os.Getpid())), 0o600); err != nil {
					fail("write live lockfile: %v", err)
				}
			case "stale-lock":
				if err := os.Symlink(fmt.Sprintf("%s-%d", host, deadPID), filepath.Join(legacy, "SingletonLock")); err != nil {
					fail("create stale SingletonLock: %v", err)
				}
			case "stale-socket":
				if err := os.Symlink(filepath.Join(sockBase, "gone.sock"), filepath.Join(legacy, "SingletonSocket")); err != nil {
					fail("create stale SingletonSocket: %v", err)
				}
			case "standalone-cookie":
				if err := os.WriteFile(filepath.Join(legacy, "SingletonCookie"), []byte("cookie"), 0o600); err != nil {
					fail("create standalone SingletonCookie: %v", err)
				}
			case "cookie-stale-lock":
				if err := os.WriteFile(filepath.Join(legacy, "SingletonCookie"), []byte("cookie"), 0o600); err != nil {
					fail("create stale SingletonCookie: %v", err)
				}
				if err := os.Symlink(fmt.Sprintf("%s-%d", host, deadPID), filepath.Join(legacy, "SingletonLock")); err != nil {
					fail("create stale companion SingletonLock: %v", err)
				}
			case "cookie-stale-socket":
				if err := os.WriteFile(filepath.Join(legacy, "SingletonCookie"), []byte("cookie"), 0o600); err != nil {
					fail("create stale SingletonCookie: %v", err)
				}
				if err := os.Symlink(filepath.Join(sockBase, "gone.sock"), filepath.Join(legacy, "SingletonSocket")); err != nil {
					fail("create stale companion SingletonSocket: %v", err)
				}
			case "stale-lockfile":
				if err := os.WriteFile(filepath.Join(legacy, "lockfile"), []byte(fmt.Sprintf("%d", deadPID)), 0o600); err != nil {
					fail("create stale lockfile: %v", err)
				}
			case "unknown-lockfile":
				if err := os.WriteFile(filepath.Join(legacy, "lockfile"), []byte("lock"), 0o600); err != nil {
					fail("create unknown lockfile: %v", err)
				}
			case "malformed-lock":
				if err := os.Symlink("not-a-host-pid", filepath.Join(legacy, "SingletonLock")); err != nil {
					fail("create malformed SingletonLock: %v", err)
				}
			}
		}

		exdev := func(old, new string) error {
			if old == legacy && new == durable {
				return &os.LinkError{Op: "rename", Old: old, New: new, Err: syscall.EXDEV}
			}
			return os.Rename(old, new)
		}
		switch moveKind {
		case "exdev":
			remoteRenameDir = exdev
		case "copy-fail":
			remoteRenameDir = exdev
			copyProfileFileFn = func(from, to string, perm os.FileMode) error {
				if filepath.Base(from) == "Fail" {
					return errors.New("injected copy failure")
				}
				return copyProfileFile(from, to, perm)
			}
		case "rename-fail":
			remoteRenameDir = func(old, new string) error {
				if old == legacy && new == durable {
					return &os.LinkError{Op: "rename", Old: old, New: new, Err: syscall.EXDEV}
				}
				if new == durable {
					return errors.New("injected rename failure")
				}
				return os.Rename(old, new)
			}
		case "race-copy":
			remoteRenameDir = exdev
			injected := false
			copyProfileFileFn = func(from, to string, perm os.FileMode) error {
				if !injected && filepath.Base(from) == "Cookies" {
					injected = true
					if err := rapidWriteFileRT(rt, durable, "Cookies", tc.RaceCookie); err != nil {
						return err
					}
				}
				return copyProfileFile(from, to, perm)
			}
		case "race-rename":
			remoteRenameDir = func(old, new string) error {
				if old == legacy && new == durable {
					return &os.LinkError{Op: "rename", Old: old, New: new, Err: syscall.EXDEV}
				}
				if new == durable {
					if err := rapidWriteFileRT(rt, durable, "Cookies", tc.RaceCookie); err != nil {
						return err
					}
					return errors.New("injected rename race")
				}
				return os.Rename(old, new)
			}
		}

		durableExistsBefore := targetKind == "existing"
		legacyValid := legacyKind == "valid"
		locked := legacyKind == "valid" && rapidLockIsLive(lockKind)
		moveFails := legacyValid && !durableExistsBefore && (moveKind == "copy-fail" || moveKind == "rename-fail")
		moveRaces := legacyValid && !durableExistsBefore && (moveKind == "race-copy" || moveKind == "race-rename")

		assertReopen := func(wantCookie string, wantCookiePresent bool) {
			reopened, reopenErr := remoteProfileDir(false)
			if reopenErr != nil || reopened != durable {
				fail("reopen = %q (%v), want %q", reopened, reopenErr, durable)
			}
			got, ok := rapidReadFileRT(rt, durable, "Cookies")
			if ok != wantCookiePresent || (wantCookiePresent && got != wantCookie) {
				fail("reopen Cookies = %q (%v), want present=%v value=%q", got, ok, wantCookiePresent, wantCookie)
			}
			rapidAssertNoMigratingEntries(rt, durableBase)
		}

		dir, openErr := remoteProfileDir(false)
		switch {
		case durableExistsBefore:
			if openErr != nil || dir != durable {
				fail("existing target open = %q (%v), want %q", dir, openErr, durable)
			}
			if got, ok := rapidReadFileRT(rt, durable, "Cookies"); !ok || got != tc.DurableCookie {
				fail("existing target Cookies = %q (%v), want %q", got, ok, tc.DurableCookie)
			}
			rapidAssertLegacyUnchanged(rt, legacyKind, legacy, theirs, tc.LegacyCookie)
			rapidAssertNoMigratingEntries(rt, durableBase)
			assertReopen(tc.DurableCookie, true)
		case locked:
			if openErr == nil || !errors.Is(openErr, errLegacyRemoteProfileLocked) {
				fail("live-locked open error = %v, want errLegacyRemoteProfileLocked", openErr)
			}
			if exists(durable) {
				fail("live-locked open created durable target %s", durable)
			}
			rapidAssertLegacyUnchanged(rt, "valid", legacy, theirs, tc.LegacyCookie)
			if lockKind == "standalone-cookie" && !exists(filepath.Join(legacy, "SingletonCookie")) {
				fail("standalone SingletonCookie disappeared while blocking migration")
			}
			rapidAssertNoMigratingEntries(rt, durableBase)
			if tc.RetryAfterOpen {
				if listener != nil {
					_ = listener.Close()
					_ = os.Remove(listenerSock)
					listener = nil
				}
				for _, name := range []string{"SingletonLock", "SingletonSocket", "SingletonCookie", "lockfile"} {
					_ = os.Remove(filepath.Join(legacy, name))
				}
				retryDir, retryErr := remoteProfileDir(false)
				switch {
				case moveFails:
					if retryErr == nil || retryDir != "" {
						fail("retry after unlock returned %q (%v), want migration failure", retryDir, retryErr)
					}
					if exists(durable) {
						fail("failed retry created durable target %s", durable)
					}
					rapidAssertLegacyUnchanged(rt, "valid", legacy, theirs, tc.LegacyCookie)
				case moveRaces:
					if retryErr != nil || retryDir != durable {
						fail("retry race = %q (%v), want %q", retryDir, retryErr, durable)
					}
					if got, ok := rapidReadFileRT(rt, durable, "Cookies"); !ok || got != tc.RaceCookie {
						fail("retry race Cookies = %q (%v), want %q", got, ok, tc.RaceCookie)
					}
					rapidAssertLegacyUnchanged(rt, "valid", legacy, theirs, tc.LegacyCookie)
					assertReopen(tc.RaceCookie, true)
					rapidAssertLegacyUnchanged(rt, "valid", legacy, theirs, tc.LegacyCookie)
				default:
					if retryErr != nil || retryDir != durable {
						fail("retry after unlock = %q (%v), want %q", retryDir, retryErr, durable)
					}
					if got, ok := rapidReadFileRT(rt, durable, "Cookies"); !ok || got != tc.LegacyCookie {
						fail("retry migrated Cookies = %q (%v), want %q", got, ok, tc.LegacyCookie)
					}
					if exists(legacy) {
						fail("legacy profile still exists after retry migration")
					}
					for _, name := range remoteLockFiles {
						if exists(filepath.Join(durable, name)) {
							fail("stale lock %s copied into durable profile after retry", name)
						}
					}
					assertReopen(tc.LegacyCookie, true)
					if exists(legacy) {
						fail("legacy profile reappeared after reopening migrated profile")
					}
				}
				rapidAssertNoMigratingEntries(rt, durableBase)
			}
		case moveFails:
			if openErr == nil || dir != "" {
				fail("failed migration returned %q (%v), want error", dir, openErr)
			}
			if errors.Is(openErr, errLegacyRemoteProfileLocked) {
				fail("failed migration reported live lock for %s: %v", moveKind, openErr)
			}
			if exists(durable) {
				fail("failed migration left durable target %s", durable)
			}
			rapidAssertLegacyUnchanged(rt, "valid", legacy, theirs, tc.LegacyCookie)
			rapidAssertNoMigratingEntries(rt, durableBase)
		case moveRaces:
			if openErr != nil || dir != durable {
				fail("race migration = %q (%v), want %q", dir, openErr, durable)
			}
			if got, ok := rapidReadFileRT(rt, durable, "Cookies"); !ok || got != tc.RaceCookie {
				fail("race durable Cookies = %q (%v), want %q", got, ok, tc.RaceCookie)
			}
			rapidAssertLegacyUnchanged(rt, "valid", legacy, theirs, tc.LegacyCookie)
			rapidAssertNoMigratingEntries(rt, durableBase)
			assertReopen(tc.RaceCookie, true)
			rapidAssertLegacyUnchanged(rt, "valid", legacy, theirs, tc.LegacyCookie)
		case legacyValid:
			if openErr != nil || dir != durable {
				fail("unlocked migration = %q (%v), want %q", dir, openErr, durable)
			}
			if got, ok := rapidReadFileRT(rt, durable, "Cookies"); !ok || got != tc.LegacyCookie {
				fail("migrated Cookies = %q (%v), want %q", got, ok, tc.LegacyCookie)
			}
			if got, ok := rapidReadFileRT(rt, filepath.Join(durable, "Default"), "Preferences"); !ok || got != "prefs-"+tc.LegacyCookie {
				fail("migrated Preferences = %q (%v)", got, ok)
			}
			if exists(legacy) {
				fail("legacy profile still exists after migration")
			}
			for _, name := range remoteLockFiles {
				if exists(filepath.Join(durable, name)) {
					fail("stale lock %s copied into durable profile", name)
				}
			}
			rapidAssertNoMigratingEntries(rt, durableBase)
			assertReopen(tc.LegacyCookie, true)
			if exists(legacy) {
				fail("legacy profile reappeared after reopening migrated profile")
			}
		default:
			if openErr != nil || dir != durable {
				fail("nonmigrating open = %q (%v), want %q", dir, openErr, durable)
			}
			if got, ok := rapidReadFileRT(rt, durable, "Cookies"); ok {
				fail("nonmigrating open copied Cookies %q", got)
			}
			rapidAssertLegacyUnchanged(rt, legacyKind, legacy, theirs, tc.LegacyCookie)
			rapidAssertNoMigratingEntries(rt, durableBase)
			assertReopen("", false)
			rapidAssertLegacyUnchanged(rt, legacyKind, legacy, theirs, tc.LegacyCookie)
		}
	})
}
