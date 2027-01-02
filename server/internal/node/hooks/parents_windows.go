package hooks

import (
	"unsafe"

	"github.com/nwverse/persona/server/internal/procinfo"
	"golang.org/x/sys/windows"
)

// Use one fresh snapshot for both the peer walk and worker checks. On
// Windows procinfo.Parent is unavailable and a parent PID may be reused.
func ParentLookup(start func(int) string, unknown error) func(int) (int, error) {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(snapshot)
	parents := map[int]int{}
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err := windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		parents[int(entry.ProcessID)] = int(entry.ParentProcessID)
	}
	return func(child int) (int, error) {
		parent, ok := parents[child]
		if !ok || parent <= 1 {
			return 0, unknown
		}
		childStart, childKnown := procinfo.WindowsStartMarkTime(start(child))
		parentStart, parentKnown := procinfo.WindowsStartMarkTime(start(parent))
		// A parent PID reused after the child started is not that child's parent.
		if !childKnown || !parentKnown || parentStart.After(childStart) {
			return 0, unknown
		}
		return parent, nil
	}
}
