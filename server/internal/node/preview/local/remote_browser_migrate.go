package local

// One-time migration of the remote browser's profile from the legacy cache location
// (localpath.PrivateCacheDir("remote-browser")) to the durable state location (localpath.PrivateStateDir). The move
// happens on first open of a policy subfolder, never merges two profiles, never touches the dev-server preview
// browser's own profile, and leaves the legacy profile untouched whenever it is locked, invalid or not private.

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

// remoteLockFiles are Chromium's single-instance profile lock files. A legacy profile holding one may belong to a
// running browser, so migration leaves it alone.
var remoteLockFiles = []string{"SingletonLock", "SingletonSocket", "SingletonCookie", "lockfile"}

// errLegacyRemoteProfileLocked reports that a legacy cache profile holds a Chromium lock file. Migration waits until
// that browser closes instead of creating an empty durable target that would prevent migrating the profile later.
var errLegacyRemoteProfileLocked = errors.New("the remote browser's legacy cache profile is in use by another browser; close it and try again")

// remoteMigrationMu serializes legacy profile migration inside this process.
var remoteMigrationMu sync.Mutex

// remoteRenameDir is os.Rename; tests replace it to simulate a cross-device (EXDEV) move.
var remoteRenameDir = os.Rename

// copyProfileFileFn copies one regular profile file; tests replace it to inject a copy failure.
var copyProfileFileFn = copyProfileFile

// remoteMigrateLog records cleanup failures that happen after the durable profile is already committed.
var remoteMigrateLog = log.Printf

// legacyRemoteProfileBase is where releases before the durable state folder kept the remote browser's profiles:
// localpath.PrivateCacheDir("remote-browser"), computed without creating the cache folder.
func legacyRemoteProfileBase() (string, bool) {
	cache, err := os.UserCacheDir()
	if err != nil || cache == "" {
		return "", false
	}
	return filepath.Join(cache, "persona", "remote-browser"), true
}

// realDir reports whether path is a directory reached directly, not through a symlink at its last component.
func realDir(path string) bool {
	st, err := os.Lstat(path)
	return err == nil && st.IsDir()
}

// migrateLegacyRemoteProfile moves the legacy cache profile for one policy into the durable target directory when
// the target does not exist yet and the legacy source is a valid private directory owned by this user without
// Chromium lock files. It returns nil without migrating when any condition does not hold.
func migrateLegacyRemoteProfile(sub, base, dir string) error {
	remoteMigrationMu.Lock()
	defer remoteMigrationMu.Unlock()
	if _, err := os.Lstat(dir); err == nil {
		return nil // the durable target already exists: never merge into it
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	legacyBase, ok := legacyRemoteProfileBase()
	if !ok {
		return nil
	}
	legacy := filepath.Join(legacyBase, sub)
	st, err := os.Lstat(legacy)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !st.IsDir() || !realDir(filepath.Dir(legacyBase)) || checkRemotePrivateDir(legacyBase) != nil || checkRemotePrivateDir(legacy) != nil {
		return nil // not a private real directory owned by this user: leave it alone
	}
	for _, name := range remoteLockFiles {
		_, err := os.Lstat(filepath.Join(legacy, name))
		if err == nil {
			return errLegacyRemoteProfileLocked
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := moveRemoteProfileDir(legacy, base, dir); err != nil {
		return fmt.Errorf("migrate remote browser profile from the legacy cache folder: %w", err)
	}
	return nil
}

// moveRemoteProfileDir places src at dst atomically: it renames when src and dst share a filesystem, and otherwise
// copies src into a 0700 temp sibling of dst under base and renames that sibling into place. The legacy source is
// removed only after dst is completely in place, and a failed copy leaves no partial target behind.
func moveRemoteProfileDir(src, base, dst string) error {
	err := remoteRenameDir(src, dst)
	if err == nil {
		return nil
	}
	if !errors.Is(err, syscall.EXDEV) {
		if _, statErr := os.Lstat(dst); statErr == nil {
			return nil // another opener placed the target first; leave the legacy source untouched
		}
		return err
	}
	tmp, err := os.MkdirTemp(base, "."+filepath.Base(dst)+".migrating-")
	if err != nil {
		return err
	}
	defer func() {
		if cleanErr := removeProfileTree(tmp); cleanErr != nil {
			remoteMigrateLog("remote browser profile migration cleanup of %s failed: %v", tmp, cleanErr)
		}
	}()
	if err := os.Chmod(tmp, 0o700); err != nil {
		return err
	}
	if err := copyProfileTree(src, tmp); err != nil {
		return err
	}
	if _, err := os.Lstat(dst); err == nil {
		return nil // another opener placed the target first; leave the legacy source untouched
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := remoteRenameDir(tmp, dst); err != nil {
		if _, statErr := os.Lstat(dst); statErr == nil {
			return nil // another opener won the race; the deferred cleanup discards the copy
		}
		return err
	}
	if err := removeProfileTree(src); err != nil {
		remoteMigrateLog("remote browser profile migrated, but removing the legacy cache profile failed: %v", err)
	}
	return nil
}

// removeProfileTree removes root and everything below it. It first makes every real directory writable and
// traversable by its owner, top-down and without following symlinks, so read-only copied directories (for example
// 0500) cannot stop cleanup, then removes the tree with os.RemoveAll.
func removeProfileTree(root string) error {
	if err := makeProfileTreeWritable(root); err != nil {
		return err
	}
	return os.RemoveAll(root)
}

// makeProfileTreeWritable chmods real directories below and including root to 0700, using Lstat and ReadDir so a
// symlink is never followed or chmodded.
func makeProfileTreeWritable(root string) error {
	info, err := os.Lstat(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if !info.IsDir() {
		return nil
	}
	if err := os.Chmod(root, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		child := filepath.Join(root, entry.Name())
		childInfo, err := os.Lstat(child)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return err
		}
		if !childInfo.IsDir() {
			continue
		}
		if err := makeProfileTreeWritable(child); err != nil {
			return err
		}
	}
	return nil
}

// copyProfileTree copies the contents of directory src into the existing directory dst, preserving regular files,
// directories and symlinks.
func copyProfileTree(src, dst string) error {
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		from := filepath.Join(src, entry.Name())
		to := filepath.Join(dst, entry.Name())
		info, err := os.Lstat(from)
		if err != nil {
			return err
		}
		switch {
		case info.IsDir():
			if err := os.Mkdir(to, 0o700); err != nil {
				return err
			}
			if err := copyProfileTree(from, to); err != nil {
				return err
			}
			if err := os.Chmod(to, info.Mode().Perm()); err != nil {
				return err
			}
		case info.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(from)
			if err != nil {
				return err
			}
			if err := os.Symlink(target, to); err != nil {
				return err
			}
		case info.Mode().IsRegular():
			if err := copyProfileFileFn(from, to, info.Mode().Perm()); err != nil {
				return err
			}
		default:
			// Sockets, devices and other special files are not copied into the migrated profile.
		}
	}
	return nil
}

// copyProfileFile copies one regular file with its permission bits.
func copyProfileFile(from, to string, perm os.FileMode) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Chmod(perm); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
