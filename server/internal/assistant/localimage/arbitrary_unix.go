//go:build unix

package localimage

import (
	"errors"
	"os"
	"syscall"
)

// openArbitraryFile opens an explicit arbitrary-path image with O_NOFOLLOW and O_NONBLOCK so a
// symlink or FIFO swapped in after Lstat cannot be followed or block the reader.
func openArbitraryFile(p string) (*os.File, error) {
	return os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}

func isSymlinkOpenError(err error) bool {
	return errors.Is(err, syscall.ELOOP)
}
