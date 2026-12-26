package herdr

import (
	"context"
	"errors"
)

// Herdr's server is not started on Windows: the node keeps reporting it missing,
// as before. The Unix launcher (systemd/detached process/flock) is excluded on
// Windows; these are the matching platform stubs.

// errUnsupportedWindows is the fixed launch failure on Windows.
var errUnsupportedWindows = errors.New("starting herdr is not supported on Windows")

// LaunchServer reports that starting the classic Herdr server is unsupported.
func LaunchServer(context.Context, string, string) (<-chan error, error) {
	return nil, errUnsupportedWindows
}

// launchServerWith is LaunchServer with injected ops; the ops are unused.
func launchServerWith(context.Context, string, string, launcherOps) (<-chan error, error) {
	return nil, errUnsupportedWindows
}

// LockDir is a no-op on Windows (the Unix flock guard has no counterpart here).
func LockDir(string) (func(), error) { return func() {}, nil }
