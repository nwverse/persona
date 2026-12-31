package local

// One-time migration of the remote browser's profile from the legacy cache location
// (localpath.PrivateCacheDir("remote-browser")) to the durable state location (localpath.PrivateStateDir). The move
// happens on first open of a policy subfolder, never merges two profiles, never touches the dev-server preview
// browser's own profile, and leaves the legacy profile untouched whenever it is live-locked, invalid or not
// private.

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
)

// remoteLockFiles are Chromium's single-instance profile lock files. A legacy profile holding one may belong to a
// running browser, so migration leaves it alone until its owner is proven gone.
var remoteLockFiles = []string{"SingletonLock", "SingletonSocket", "SingletonCookie", "lockfile"}

// remoteCompanionLockFiles can identify their live owner. SingletonCookie carries no owner identity and only counts
// as stale when at least one of these companions exists and every present companion is proven stale.
var remoteCompanionLockFiles = []string{"SingletonLock", "SingletonSocket", "lockfile"}

// remoteSocketProbeTimeout bounds the Unix socket probe that tells a live Chromium singleton socket from a stale
// socket left behind by a crash.
const remoteSocketProbeTimeout = 200 * time.Millisecond

// errLegacyRemoteProfileLocked reports that a legacy cache profile holds a live Chromium lock. Migration waits until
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

// hostPIDLockState reads a Chromium "<host>-<pid>" lock target. live says whether the lock is held by a live
// process; known is false when the target does not have that shape or the local host cannot be determined, in which
// case callers keep the lock conservatively because its owner cannot be disproved. A lock from another host is
// also kept, since its process cannot be checked here.
func hostPIDLockState(target string) (live, known bool) {
	i := strings.LastIndexByte(target, '-')
	if i <= 0 || i == len(target)-1 {
		return false, false
	}
	host := target[:i]
	pid, err := strconv.Atoi(target[i+1:])
	if err != nil || pid <= 0 {
		return false, false
	}
	local, err := os.Hostname()
	if err != nil || local == "" {
		return false, false
	}
	if host != local {
		return true, true
	}
	return osproc.AliveMine(pid), true
}

// lockFileContentLive reads a lock file that holds a PID or "<host>-<pid>". An empty or unknown format stays
// conservative because it cannot disprove a live owner.
func lockFileContentLive(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	buf := make([]byte, 128)
	n, err := f.Read(buf)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	content := strings.TrimSpace(string(buf[:n]))
	if content == "" {
		return true, nil
	}
	if pid, err := strconv.Atoi(content); err == nil {
		if pid <= 0 {
			return true, nil
		}
		return osproc.AliveMine(pid), nil
	}
	if live, known := hostPIDLockState(content); known {
		return live, nil
	}
	return true, nil
}

// socketLockLive probes a Unix domain singleton socket. A connection refusal, missing target or non-socket file is
// a stale Chromium socket left by a crash; a successful connection or an inconclusive probe error is treated as a
// live browser.
func socketLockLive(path string, st os.FileInfo) (bool, error) {
	if st.Mode()&os.ModeSymlink == 0 && !st.Mode().IsRegular() && st.Mode()&os.ModeSocket == 0 {
		return true, nil
	}
	target := path
	if st.Mode()&os.ModeSymlink != 0 {
		link, err := os.Readlink(path)
		if err != nil {
			return false, err
		}
		if link == "" {
			return true, nil
		}
		if !filepath.IsAbs(link) {
			link = filepath.Join(filepath.Dir(path), link)
		}
		target = link
	}
	conn, err := net.DialTimeout("unix", target, remoteSocketProbeTimeout)
	if err == nil {
		_ = conn.Close()
		return true, nil
	}
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ENOTSOCK) ||
		errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return true, nil
}

// lockEntryExists reports whether one Chromium lock entry exists in dir, without following a final symlink.
func lockEntryExists(dir, name string) (bool, error) {
	_, err := os.Lstat(filepath.Join(dir, name))
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

// lockFileLive reports whether one Chromium companion lock entry in dir is held by a live or unprovable owner. It
// returns false only for entries proven stale, so migration can clean them up and proceed.
func lockFileLive(dir, name string) (bool, error) {
	path := filepath.Join(dir, name)
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	switch name {
	case "SingletonLock", "lockfile":
		if st.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return false, err
			}
			if live, known := hostPIDLockState(target); known {
				return live, nil
			}
			return true, nil
		}
		if st.Mode().IsRegular() {
			return lockFileContentLive(path)
		}
		return true, nil
	case "SingletonSocket":
		return socketLockLive(path, st)
	case "SingletonCookie":
		// SingletonCookie carries no owner identity; legacyProfileLocked classifies it with the companion set.
		return true, nil
	default:
		return true, nil
	}
}

// legacyProfileLocked reports whether the legacy profile holds a live or unprovable lock. A standalone
// SingletonCookie has no companion proving its owner gone, so it stays conservatively blocking; only when at
// least one companion lock exists and every present companion is proven stale may migration clean all lock entries.
func legacyProfileLocked(dir string) (bool, error) {
	companionPresent := false
	for _, name := range remoteCompanionLockFiles {
		present, err := lockEntryExists(dir, name)
		if err != nil {
			return false, err
		}
		if !present {
			continue
		}
		companionPresent = true
		live, err := lockFileLive(dir, name)
		if err != nil {
			return false, err
		}
		if live {
			return true, nil
		}
	}
	cookiePresent, err := lockEntryExists(dir, "SingletonCookie")
	if err != nil {
		return false, err
	}
	if !companionPresent {
		return cookiePresent, nil
	}
	return false, nil
}

// removeStaleRemoteLocks removes lock entries already classified as stale so the migrated profile starts clean.
func removeStaleRemoteLocks(dir string) error {
	for _, name := range remoteLockFiles {
		err := os.Remove(filepath.Join(dir, name))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// migrateLegacyRemoteProfile moves the legacy cache profile for one policy into the durable target directory when
// the target does not exist yet and the legacy source is a valid private directory owned by this user without a
// live Chromium lock. It cleans stale crash-left locks when their owner is proven gone and returns nil without
// migrating when any other condition does not hold.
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
	locked, err := legacyProfileLocked(legacy)
	if err != nil {
		return err
	}
	if locked {
		return errLegacyRemoteProfileLocked
	}
	if err := removeStaleRemoteLocks(legacy); err != nil {
		return fmt.Errorf("clear stale remote browser profile locks: %w", err)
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
