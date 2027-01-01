package demo

import (
	"os"
	"path/filepath"
	"regexp"
	"syscall"
)

// A working directory holds frames of the page, so it must not outlive the program, not even after kill -9. Each one
// contains a file this process keeps locked; the system drops the lock when the process ends, however it ends.
// A process number would not do: it is soon given to another program.
const lockName = ".demo-recorder-lock"

var workDirRE = regexp.MustCompile(`^demo-recorder-[0-9]+$`)

type workDir struct {
	path string
	lock *os.File
}

func newWorkDir(parent string) (*workDir, error) {
	dir, err := os.MkdirTemp(parent, "demo-recorder-")
	if err != nil {
		return nil, err
	}
	lock, err := takeLock(dir)
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	return &workDir{dir, lock}, nil
}

// takeLock returns the locked file, which stays open until the directory is removed. The lock gets its name only once it
// is held: another run never sees one that is merely not taken yet.
func takeLock(dir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, lockName+".new"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	if err := os.Rename(f.Name(), filepath.Join(dir, lockName)); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func (w *workDir) remove() error {
	err := os.RemoveAll(w.path)
	w.lock.Close()
	return err
}

// clearLeftovers removes the working directories in parent that earlier runs of this user left when they were killed.
// It touches a directory only when the name is ours, it belongs to uid, and no process holds its lock any more.
func clearLeftovers(parent string, uid int) (removed int) {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return 0
	}
	for _, e := range entries {
		if !workDirRE.MatchString(e.Name()) {
			continue
		}
		dir := filepath.Join(parent, e.Name())
		if !ownedDir(dir, uid) || !abandoned(dir) {
			continue
		}
		if os.RemoveAll(dir) == nil {
			removed++
		}
	}
	return removed
}

// ownedDir refuses links: what they point to is not ours to judge.
func ownedDir(dir string, uid int) bool {
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() {
		return false
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	return ok && int(sys.Uid) == uid
}

// abandoned reports that the directory has a lock and nobody holds it. Without a lock file it is not one of ours, or
// it is being made right now.
func abandoned(dir string) bool {
	f, err := os.OpenFile(filepath.Join(dir, lockName), os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil
}
