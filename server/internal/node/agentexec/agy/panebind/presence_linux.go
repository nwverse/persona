package panebind

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

const (
	// DefaultProcLocksPath is the Linux kernel lock table inspected by PresenceLockState.
	DefaultProcLocksPath = "/proc/locks"
	defaultMountInfoPath = "/proc/self/mountinfo"
)

type linuxLockTarget struct {
	file   LockFile
	path   string
	mntID  uint64
	hasMnt bool
}

type mountInfoEntry struct {
	mntID      uint64
	major      uint32
	minor      uint32
	mountPoint string
}

type mountInfoTable struct {
	byID    map[uint64]mountInfoEntry
	entries []mountInfoEntry
}

func statLinuxLockTarget(path string) (linuxLockTarget, LockState) {
	info, state := PresenceFile(path)
	if info == nil {
		return linuxLockTarget{}, state
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return linuxLockTarget{}, LockUnknown
	}
	target := linuxLockTarget{
		file: LockFile{
			Major: unix.Major(uint64(st.Dev)),
			Minor: unix.Minor(uint64(st.Dev)),
			Ino:   uint64(st.Ino),
		},
		path: path,
	}
	var stx unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, path, unix.AT_STATX_SYNC_AS_STAT, unix.STATX_INO|unix.STATX_MNT_ID, &stx); err == nil &&
		stx.Mask&unix.STATX_MNT_ID != 0 && stx.Ino == target.file.Ino {
		target.mntID = stx.Mnt_id
		target.hasMnt = true
	}
	return target, LockFree
}

func unescapeMountInfoPath(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) &&
			s[i+1] >= '0' && s[i+1] <= '7' &&
			s[i+2] >= '0' && s[i+2] <= '7' &&
			s[i+3] >= '0' && s[i+3] <= '7' {
			v := (s[i+1]-'0')*64 + (s[i+2]-'0')*8 + (s[i+3] - '0')
			b.WriteByte(v)
			i += 3
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func parseMountInfo(data []byte) mountInfoTable {
	t := mountInfoTable{byID: map[uint64]mountInfoEntry{}}
	for _, raw := range bytes.Split(data, []byte{'\n'}) {
		fields := strings.Fields(string(raw))
		if len(fields) < 5 {
			continue
		}
		mntID, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			continue
		}
		majStr, minStr, ok := strings.Cut(fields[2], ":")
		if !ok {
			continue
		}
		maj, err1 := strconv.ParseUint(majStr, 10, 32)
		min, err2 := strconv.ParseUint(minStr, 10, 32)
		if err1 != nil || err2 != nil {
			continue
		}
		e := mountInfoEntry{
			mntID:      mntID,
			major:      uint32(maj),
			minor:      uint32(min),
			mountPoint: unescapeMountInfoPath(fields[4]),
		}
		t.byID[mntID] = e
		t.entries = append(t.entries, e)
	}
	return t
}

func (t mountInfoTable) superblockDev(target linuxLockTarget) (uint32, uint32, bool) {
	if target.hasMnt {
		if e, ok := t.byID[target.mntID]; ok {
			return e.major, e.minor, true
		}
	}
	if target.path == "" {
		return 0, 0, false
	}
	resolved := target.path
	if eval, err := filepath.EvalSymlinks(resolved); err == nil {
		resolved = eval
	}
	if abs, err := filepath.Abs(resolved); err == nil {
		resolved = filepath.Clean(abs)
	}
	bestLen := -1
	var best mountInfoEntry
	for _, e := range t.entries {
		mp := e.mountPoint
		if mp == "" {
			continue
		}
		if mp == "/" {
			if bestLen < 1 {
				bestLen, best = 1, e
			}
			continue
		}
		if resolved == mp || (strings.HasPrefix(resolved, mp) && len(resolved) > len(mp) && resolved[len(mp)] == '/') {
			if len(mp) > bestLen {
				bestLen, best = len(mp), e
			}
		}
	}
	if bestLen < 0 {
		return 0, 0, false
	}
	return best.major, best.minor, true
}

func heldInodes(held map[LockFile]bool) map[uint64]bool {
	inos := make(map[uint64]bool, len(held))
	for f := range held {
		inos[f.Ino] = true
	}
	return inos
}

func matchLinuxLockHeld(target linuxLockTarget, held map[LockFile]bool, heldInos map[uint64]bool, loadMountInfo func() (mountInfoTable, bool)) bool {
	if held[target.file] {
		return true
	}
	if !heldInos[target.file.Ino] {
		return false
	}
	// On Linux filesystems with subvolume/synthetic st_dev (notably Btrfs subvolumes),
	// stat(2) reports the subvolume's anonymous device while /proc/locks writes
	// inode->i_sb->s_dev (the mount's superblock device in /proc/self/mountinfo).
	mounts, ok := loadMountInfo()
	if !ok {
		return false
	}
	maj, min, ok := mounts.superblockDev(target)
	if !ok || (maj == target.file.Major && min == target.file.Minor) {
		return false
	}
	return held[LockFile{Major: maj, Minor: min, Ino: target.file.Ino}]
}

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
// (major, minor, inode) — or its mount superblock device on subvolume filesystems such as Btrfs — against procLocksPath
// (#14561). If procLocksPath cannot be read, it returns LockUnknown so the caller falls back to transcript activity
// instead of calling flock.
func PresenceLockStateAt(path, procLocksPath string) LockState {
	return presenceLockStatesAt([]string{path}, procLocksPath, defaultMountInfoPath)[0]
}

// PresenceLockStates is PresenceLockState for each of paths, reading /proc/locks once.
func PresenceLockStates(paths []string) []LockState {
	return PresenceLockStatesAt(paths, DefaultProcLocksPath)
}

// PresenceLockStatesAt is PresenceLockStateAt for each of paths, with procLocksPath read once for all of them, and
// only when one of the lock files exists. Every file is stat-ed before the read, as PresenceLockStateAt does for its
// one: a lock file an agy CLI creates and takes after the read is then missing, never free.
func PresenceLockStatesAt(paths []string, procLocksPath string) []LockState {
	return presenceLockStatesAt(paths, procLocksPath, defaultMountInfoPath)
}

func presenceLockStatesAt(paths []string, procLocksPath, mountInfoPath string) []LockState {
	if len(paths) == 0 {
		return nil
	}
	states := make([]LockState, len(paths))
	targets := make([]linuxLockTarget, len(paths))
	exist := false
	for i, path := range paths {
		target, state := statLinuxLockTarget(path)
		states[i] = state
		if state == LockFree {
			targets[i], exist = target, true
		}
	}
	if !exist {
		return states
	}
	data, err := os.ReadFile(procLocksPath)
	if err != nil {
		for i := range paths {
			if states[i] == LockFree {
				states[i] = LockUnknown
			}
		}
		return states
	}
	held := LocksHeld(data)
	inos := heldInodes(held)
	var (
		mounts       mountInfoTable
		mountsLoaded bool
		mountsOK     bool
	)
	loadMountInfo := func() (mountInfoTable, bool) {
		if !mountsLoaded {
			mountsLoaded = true
			if raw, rerr := os.ReadFile(mountInfoPath); rerr == nil {
				mounts, mountsOK = parseMountInfo(raw), true
			}
		}
		return mounts, mountsOK
	}
	for i := range paths {
		if states[i] != LockFree {
			continue
		}
		if matchLinuxLockHeld(targets[i], held, inos, loadMountInfo) {
			states[i] = LockHeld
		}
	}
	return states
}
