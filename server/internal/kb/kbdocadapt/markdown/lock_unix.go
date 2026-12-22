//go:build !windows

package markdown

import (
	"os"
	"syscall"
)

func lockWriterFile(file *os.File) error {
	return syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}
