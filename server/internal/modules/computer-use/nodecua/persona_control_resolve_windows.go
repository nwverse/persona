//go:build windows

package nodecua

// persona_control_resolve_windows.go resolves a Windows pid or HWND to its owner process image so window-aware
// persona_native targets work on Windows without shelling out. Both lookups fail closed on invalid ids, missing
// windows or processes whose full image path cannot be queried.

import (
	"strings"

	"golang.org/x/sys/windows"
)

func platformLookupWindowsAppByPID(pid int) (string, string, bool) {
	if pid <= 0 {
		return "", "", false
	}
	return windowsAppIdentity(uint32(pid))
}

func platformLookupWindowsAppByWindowID(windowID int) (string, string, bool) {
	if windowID <= 0 {
		return "", "", false
	}
	hwnd := windows.HWND(uintptr(windowID))
	if !windows.IsWindow(hwnd) {
		return "", "", false
	}
	var pid uint32
	if _, err := windows.GetWindowThreadProcessId(hwnd, &pid); err != nil || pid == 0 {
		return "", "", false
	}
	return windowsAppIdentity(pid)
}

func windowsAppIdentity(pid uint32) (string, string, bool) {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil || handle == 0 {
		return "", "", false
	}
	defer windows.CloseHandle(handle)
	buf := make([]uint16, 1024)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(handle, 0, &buf[0], &size); err != nil || size == 0 {
		return "", "", false
	}
	if int(size) > len(buf) {
		size = uint32(len(buf))
	}
	path := strings.TrimSpace(windows.UTF16ToString(buf[:size]))
	if path == "" {
		return "", "", false
	}
	name := windowsProcessBaseName(path)
	if name == "" {
		name = path
	}
	return name, path, true
}

func windowsProcessBaseName(path string) string {
	path = strings.TrimSpace(path)
	if i := strings.LastIndexAny(path, `\/`); i >= 0 {
		return path[i+1:]
	}
	return path
}
