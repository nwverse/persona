//go:build !linux && !darwin && !windows

package doctor

import "errors"

// ProcessArgv fails closed on platforms without kernel argv inspection.
func ProcessArgv(int) ([]string, error) {
	return nil, errors.New("authoritative process arguments unsupported on this platform")
}

// ProcessExecPath fails closed on platforms without kernel executable lookup.
func ProcessExecPath(int) (string, error) {
	return "", errors.New("process executables unsupported on this platform")
}
