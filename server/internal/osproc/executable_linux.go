package osproc

import (
	"os"
	"strconv"
	"strings"
)

// ProcessExecPath is the executable the kernel ran for pid: /proc/<pid>/exe
// (a file replaced on disk since keeps its path, without " (deleted)").
func ProcessExecPath(pid int) (string, error) {
	p, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe")
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(p, " (deleted)"), nil
}
