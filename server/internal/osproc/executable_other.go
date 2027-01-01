//go:build !linux && !darwin && !windows

package osproc

import (
	"errors"
)

// ProcessExecPath fails closed on platforms without kernel executable lookup.
func ProcessExecPath(int) (string, error) {
	return "", errors.New("process executables unsupported on this platform")
}
