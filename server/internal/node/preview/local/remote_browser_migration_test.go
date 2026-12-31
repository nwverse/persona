package local

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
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
	for _, lock := range remoteLockFiles {
		t.Run(lock, func(t *testing.T) {
			cacheRoot, stateRoot := remoteStateEnv(t)
			legacy := filepath.Join(cacheRoot, "remote-browser", "strict")
			writeProfileFile(t, legacy, "Cookies", "legacy-cookie")
			lockPath := filepath.Join(legacy, lock)
			if lock == "SingletonLock" {
				if err := os.Symlink("host-1234", lockPath); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(lockPath, []byte("lock"), 0o600); err != nil {
				t.Fatal(err)
			}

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
			if !exists(lockPath) {
				t.Fatalf("legacy lock file %s disappeared", lock)
			}

			// The old browser exits and its lock file is gone: reopening migrates the legacy sign-in state once.
			if err := os.Remove(lockPath); err != nil {
				t.Fatal(err)
			}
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
