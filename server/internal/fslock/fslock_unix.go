//go:build !windows

package fslock

import (
	"os"
	"syscall"
)

// LockFile opens or creates path (0600) and acquires an exclusive advisory lock until the returned unlock func runs.
func LockFile(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	return flockExclusive(f)
}

// LockDir acquires an exclusive advisory lock on dir itself until the returned unlock func runs.
// windowsLockName is ignored on Unix, where directory inodes can be locked directly without leaving a lock file behind.
func LockDir(dir, _ string) (func(), error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	return flockExclusive(f)
}

func flockExclusive(f *os.File) (func(), error) {
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}
