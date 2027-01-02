//go:build !windows

package agentbrowser

import (
	"os"
	"syscall"
)

// openPolicyFile refuses to follow a symbolic link at open time on Unix platforms.
func openPolicyFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
}
