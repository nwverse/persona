//go:build !linux && !darwin

package node

import (
	"context"
	"os"
)

// agyPresenceLocks leaves the terminal's conversation unknown on platforms without an open-file probe.
func agyPresenceLocks(context.Context, int) string { return "" }

// agyPresenceLockState reports only whether the presence file exists so the caller uses the non-locking fallback.
func agyPresenceLockState(path string) agyLockState {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return agyLockMissing
	}
	return agyLockUnknown
}
