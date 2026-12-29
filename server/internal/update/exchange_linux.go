package update

import (
	"errors"

	"golang.org/x/sys/unix"
)

// exchange swaps two existing files in one step. It fails with os.ErrNotExist when either is missing.
func exchange(a, b string) error {
	err := unix.Renameat2(unix.AT_FDCWD, a, unix.AT_FDCWD, b, unix.RENAME_EXCHANGE)
	if errors.Is(err, unix.EINVAL) { // the file system does not know the flag
		return errors.ErrUnsupported
	}
	return err
}
