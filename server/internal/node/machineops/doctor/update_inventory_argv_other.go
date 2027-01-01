//go:build !linux && !darwin && !windows

package doctor

import "errors"

// ProcessArgv fails closed on platforms without kernel argv inspection.
func ProcessArgv(int) ([]string, error) {
	return nil, errors.New("authoritative process arguments unsupported on this platform")
}
