//go:build !linux

package hostproc

// SetOpenFilesForTest is a no-op off Linux where HasOpenFile always returns false.
func SetOpenFilesForTest(func(pid int) []string) func() { return func() {} }

// HasOpenFile reports false off Linux where /proc/<pid>/fd is unavailable.
func HasOpenFile(int, string) bool { return false }
