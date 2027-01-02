//go:build !windows

package nodebrowser

import "context"

// platformWindowsDesktop is unavailable off Windows; tests exercise Windows behavior through the windowsDesktop seam.
func platformWindowsDesktop(context.Context) string { return "" }
