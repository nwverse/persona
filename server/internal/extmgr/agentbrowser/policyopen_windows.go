//go:build windows

package agentbrowser

import "os"

// openPolicyFile keeps Windows builds portable; Lstat and SameFile reject symlinks and swaps.
func openPolicyFile(path string) (*os.File, error) {
	return os.Open(path)
}
