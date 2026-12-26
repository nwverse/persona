package update

import "golang.org/x/sys/unix"

// exchange swaps two existing files in one step. It fails with os.ErrNotExist when either is missing.
func exchange(a, b string) error { return unix.RenamexNp(a, b, unix.RENAME_SWAP) }
