//go:build windows

package nodebrowser

import (
	"context"
	"errors"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32Desktop = windows.NewLazySystemDLL("user32.dll")

	procOpenInputDesktop = user32Desktop.NewProc("OpenInputDesktop")
	procCloseDesktop     = user32Desktop.NewProc("CloseDesktop")
	desktopReadObjects   = uintptr(0x0001)
)

// platformWindowsDesktop reports the interactive desktop state of this process's Windows session: "active",
// "locked" (locked workstation or secure input desktop) or "away" (no active interactive session). It uses Win32
// APIs only and never spawns cmd.exe or PowerShell.
func platformWindowsDesktop(ctx context.Context) string {
	if ctx.Err() != nil {
		return "away"
	}
	var sessionID uint32
	if err := windows.ProcessIdToSessionId(uint32(os.Getpid()), &sessionID); err != nil || sessionID == 0 {
		return "away"
	}
	var sessions *windows.WTS_SESSION_INFO
	var count uint32
	if err := windows.WTSEnumerateSessions(0, 0, 1, &sessions, &count); err != nil || sessions == nil {
		return "away"
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(sessions)))
	entries := unsafe.Slice(sessions, int(count))
	found := false
	active := false
	for _, entry := range entries {
		if entry.SessionID != sessionID {
			continue
		}
		found = true
		active = entry.State == windows.WTSActive
		break
	}
	if !found || !active {
		return "away"
	}
	handle, _, callErr := procOpenInputDesktop.Call(0, 0, desktopReadObjects)
	if handle == 0 {
		if errors.Is(callErr, windows.ERROR_ACCESS_DENIED) {
			return "locked"
		}
		return "away"
	}
	procCloseDesktop.Call(handle)
	return "active"
}
