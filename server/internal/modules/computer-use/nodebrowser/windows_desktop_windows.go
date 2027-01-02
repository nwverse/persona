//go:build windows

package nodebrowser

import (
	"context"
	"errors"
	"os"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32Desktop = windows.NewLazySystemDLL("user32.dll")

	procOpenInputDesktop          = user32Desktop.NewProc("OpenInputDesktop")
	procCloseDesktop              = user32Desktop.NewProc("CloseDesktop")
	procGetThreadDesktop          = user32Desktop.NewProc("GetThreadDesktop")
	procGetUserObjectInformationW = user32Desktop.NewProc("GetUserObjectInformationW")
)

const (
	desktopReadObjects   = uintptr(0x0001)
	desktopSwitchDesktop = uintptr(0x0100)
	uoiName              = uintptr(2)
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
	handle, _, callErr := procOpenInputDesktop.Call(0, 0, desktopReadObjects|desktopSwitchDesktop)
	if handle == 0 {
		if errors.Is(callErr, windows.ERROR_ACCESS_DENIED) {
			return "locked"
		}
		return "away"
	}
	defer procCloseDesktop.Call(handle)
	inputDesktop, ok := desktopObjectName(handle)
	if !ok {
		return "away"
	}
	threadDesktop, _, _ := procGetThreadDesktop.Call(uintptr(windows.GetCurrentThreadId()))
	if threadDesktop == 0 {
		return "away"
	}
	currentDesktop, ok := desktopObjectName(threadDesktop)
	if !ok {
		return "away"
	}
	if !strings.EqualFold(inputDesktop, currentDesktop) {
		return "locked"
	}
	return "active"
}

func desktopObjectName(handle uintptr) (string, bool) {
	var buf [128]uint16
	var needed uint32
	ok, _, _ := procGetUserObjectInformationW.Call(handle, uoiName, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf))*2, uintptr(unsafe.Pointer(&needed)))
	if ok == 0 || needed > uint32(len(buf))*2 {
		return "", false
	}
	name := windows.UTF16ToString(buf[:])
	if name == "" {
		return "", false
	}
	return name, true
}
