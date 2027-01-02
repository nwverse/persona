package panebind

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

// DefaultProcLocksPath is the Linux kernel lock table inspected by PresenceLockState.
const DefaultProcLocksPath = "/proc/locks"

// PresenceLocks reads the process's open files from /proc.
func PresenceLocks(ctx context.Context, pid int) string {
	files, _ := OpenFiles(ctx, pid)
	return PresenceConversation(files)
}

// OpenFiles returns the paths pid has open from /proc/<pid>/fd; false when they cannot be read.
func OpenFiles(_ context.Context, pid int) ([]string, bool) {
	dir := filepath.Join("/proc", strconv.Itoa(pid), "fd")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, false
	}
	files := make([]string, 0, len(entries))
	for _, e := range entries {
		if target, err := os.Readlink(filepath.Join(dir, e.Name())); err == nil {
			files = append(files, target)
		}
	}
	return files, true
}

// PresenceLockState tests presence/<conversation>.lock without taking flock using /proc/locks (#14561).
func PresenceLockState(path string) LockState {
	return PresenceLockStateAt(path, DefaultProcLocksPath)
}

// PresenceLockStateAt tests presence/<conversation>.lock without taking flock: it stats the lock file and matches its
// (major, minor, inode) against procLocksPath (#14561). If procLocksPath cannot be read, it returns LockUnknown so the
// caller falls back to transcript activity instead of calling flock.
func PresenceLockStateAt(path, procLocksPath string) LockState {
	info, state := PresenceFile(path)
	if info == nil {
		return state
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return LockUnknown
	}
	data, err := os.ReadFile(procLocksPath)
	if err != nil {
		return LockUnknown
	}
	if LocksHasDevIno(data, unix.Major(uint64(st.Dev)), unix.Minor(uint64(st.Dev)), uint64(st.Ino)) {
		return LockHeld
	}
	return LockFree
}

// PresenceLockStates is PresenceLockState for each of paths, reading /proc/locks once.
func PresenceLockStates(paths []string) []LockState {
	return PresenceLockStatesAt(paths, DefaultProcLocksPath)
}

// PresenceLockStatesAt is PresenceLockStateAt for each of paths, with procLocksPath read once for all of them, and
// only when one of the lock files exists. Every file is stat-ed before the read, as PresenceLockStateAt does for its
// one: a lock file an agy CLI creates and takes after the read is then missing, never free.
func PresenceLockStatesAt(paths []string, procLocksPath string) []LockState {
	states := make([]LockState, len(paths))
	files := make([]LockFile, len(paths))
	exist := false
	for i, path := range paths {
		info, state := PresenceFile(path)
		if info == nil {
			states[i] = state
			continue
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			states[i] = LockUnknown
			continue
		}
		files[i], exist = LockFile{Major: unix.Major(uint64(st.Dev)), Minor: unix.Minor(uint64(st.Dev)), Ino: uint64(st.Ino)}, true
		states[i] = LockFree // until /proc/locks says otherwise
	}
	if !exist {
		return states
	}
	data, err := os.ReadFile(procLocksPath)
	var held map[LockFile]bool
	if err == nil {
		held = LocksHeld(data)
	}
	for i := range paths {
		if states[i] != LockFree {
			continue
		}
		switch {
		case err != nil:
			states[i] = LockUnknown
		case held[files[i]]:
			states[i] = LockHeld
		}
	}
	return states
}

// PresenceLockOwnedByPIDs reports whether path holds an active kernel FLOCK WRITE
// lock in /proc/locks owned by any process in pids, without taking flock or
// falling back to open brain directories (#53515).
func PresenceLockOwnedByPIDs(ctx context.Context, path string, pids []int) bool {
	return PresenceLockOwnedByPIDsAt(ctx, path, DefaultProcLocksPath, pids, OpenFiles)
}

// PresenceLockOwnedByPIDsAt is PresenceLockOwnedByPIDs with injectable procLocksPath
// and open-file reader for deterministic tests.
func PresenceLockOwnedByPIDsAt(
	ctx context.Context,
	path, procLocksPath string,
	pids []int,
	openFiles func(context.Context, int) ([]string, bool),
) bool {
	if path == "" || len(pids) == 0 {
		return false
	}
	info, _ := PresenceFile(path)
	if info == nil {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	data, err := os.ReadFile(procLocksPath)
	if err != nil {
		return false
	}
	target := LockFile{
		Major: unix.Major(uint64(st.Dev)),
		Minor: unix.Minor(uint64(st.Dev)),
		Ino:   uint64(st.Ino),
	}
	holders := LockHoldersForFile(data, target)
	if len(holders) == 0 {
		return false
	}
	hasUnknownOwner := false
	for _, holder := range holders {
		if holder <= 0 {
			hasUnknownOwner = true
			continue
		}
		if slices.Contains(pids, holder) {
			return true
		}
	}
	// Only fall back to open-FD matching when /proc/locks cannot identify a
	// positive holder PID (e.g. -1 for an inherited FLOCK whose creator exited);
	// when /proc/locks names a different positive holder, a stale open FD in
	// another pane must never claim ownership (#53515).
	if !hasUnknownOwner || openFiles == nil {
		return false
	}
	for _, pid := range pids {
		if pid <= 0 || ctx.Err() != nil {
			continue
		}
		if files, ok := openFiles(ctx, pid); ok && filesHaveSameLock(files, path, info) {
			return true
		}
	}
	return false
}
