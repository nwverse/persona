//go:build !windows

package runtimehost

import "context"

// listenPipe: runtimes dial the Unix socket here (runtimepipe_windows.go).
func (rh *Host) listenPipe(context.Context) {}
