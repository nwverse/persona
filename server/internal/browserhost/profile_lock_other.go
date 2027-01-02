//go:build !unix

package browserhost

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
)

// ErrProfileLocked reports that another live process holds the profile lock.
var ErrProfileLocked = errors.New("profile is owned by live node process")

// ProfileLock is an exclusive cross-process lock on one stable profile lock file.
type ProfileLock struct {
	f *os.File
}

// LockProfile is unavailable where flock is not supported; callers fail closed.
func LockProfile(path, owner string) (*ProfileLock, error) {
	return nil, fmt.Errorf("profile lock %s is unavailable on this platform", path)
}

// Release releases the lock.
func (l *ProfileLock) Release() {}

// BrowserPipe is unavailable where inherited CDP pipe fds are not supported; callers fail closed.
type BrowserPipe struct {
	f *os.File
}

// NewBrowserPipeCommand is unavailable on this platform; callers fail closed.
func NewBrowserPipeCommand(path string, args []string, stderr io.Writer) (*exec.Cmd, *BrowserPipe, error) {
	return nil, nil, errors.New("CDP pipe transport is unavailable on this platform")
}

// Started returns no pipe ends.
func (p *BrowserPipe) Started() (io.ReadCloser, io.WriteCloser) { return nil, nil }

// Close releases the pipe.
func (p *BrowserPipe) Close() error { return nil }
