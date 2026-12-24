//go:build unix

package tuisubmit

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func lockTUIInputs(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func tuiPaneProcessGone(pid int) bool {
	return pid > 1 && errors.Is(unix.Kill(pid, 0), unix.ESRCH) && errors.Is(unix.Kill(-pid, 0), unix.ESRCH)
}
