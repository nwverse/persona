//go:build !unix

package browserhost

import (
	"errors"
	"fmt"
)

// ErrProfileLocked reports that another live process holds the profile lock.
var ErrProfileLocked = errors.New("profile is owned by live node process")

// ProfileLock is an exclusive cross-process lock on one stable profile lock file.
type ProfileLock struct{}

// LockProfile is unavailable where flock is not supported; callers fail closed.
func LockProfile(path, owner string) (*ProfileLock, error) {
	return nil, fmt.Errorf("profile lock %s is unavailable on this platform", path)
}

// Release releases the lock.
func (l *ProfileLock) Release() {}
