//go:build !linux && !darwin

package herdr

import (
	"context"
	"errors"
	"runtime"
)

// HeldSockets has nothing to add on Windows: a named pipe is there exactly as long as its server, so herdr's word
// holds. Elsewhere nobody can tell.
func HeldSockets(context.Context) ([]string, error) {
	if runtime.GOOS == "windows" {
		return nil, nil
	}
	return nil, errors.New("the system does not tell who holds a socket")
}
