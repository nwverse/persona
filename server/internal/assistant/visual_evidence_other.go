//go:build !unix

package assistant

import "os"

// openVisualRootFile opens rel strictly inside root on non-Unix platforms.
func openVisualRootFile(root *os.Root, rel string) (*os.File, error) {
	return root.Open(rel)
}
