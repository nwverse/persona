//go:build !windows

package noderunner

import (
	"os"
	"syscall"
)

// redirectStderr also captures runtime diagnostics written straight to fd 2.
func redirectStderr(f *os.File) (func(), error) {
	saved, err := syscall.Dup(2)
	if err != nil {
		return nil, err
	}
	syscall.CloseOnExec(saved)
	if err = syscall.Dup2(int(f.Fd()), 2); err != nil {
		syscall.Close(saved)
		return nil, err
	}
	return func() { _ = syscall.Dup2(saved, 2); _ = syscall.Close(saved) }, nil
}
