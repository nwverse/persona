package osproc

import (
	"golang.org/x/sys/unix"
)

// ProcessExecPath is the executable the kernel ran for pid: KERN_PROCARGS2's
// executable path, which a process that renames itself leaves alone.
func ProcessExecPath(pid int) (string, error) {
	data, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return "", err
	}
	return ParseDarwinExecPath(data)
}
