package desktop

import (
	"context"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	assocfIsProtocol = 0x1000 // ASSOCF_IS_PROTOCOL
	assocStrCommand  = 1      // ASSOCSTR_COMMAND
	assocStrAppID    = 21     // ASSOCSTR_APPID
)

var assocQueryString = windows.NewLazySystemDLL("shlwapi.dll").NewProc("AssocQueryStringW")

// assocString is what the shell associates with the URL scheme (AssocQueryString), "" for nothing.
func assocString(scheme string, what uint32) string {
	s, err := windows.UTF16PtrFromString(scheme)
	if err != nil || assocQueryString.Find() != nil {
		return ""
	}
	buf := make([]uint16, 1024)
	n := uint32(len(buf))
	r, _, _ := assocQueryString.Call(assocfIsProtocol, uintptr(what), uintptr(unsafe.Pointer(s)), 0,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n)))
	if r != 0 || n == 0 || n > uint32(len(buf)) {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

// shellOpen opens a link as the shell would. ShellExecute wants COM set up on its thread (a packaged app's protocol is
// activated through it), so it runs on a thread of its own.
func shellOpen(link string) error {
	errc := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED|windows.COINIT_DISABLE_OLE1DDE); err == nil {
			defer windows.CoUninitialize()
		}
		verb, _ := windows.UTF16PtrFromString("open")
		file, err := windows.UTF16PtrFromString(link)
		if err != nil {
			errc <- err
			return
		}
		errc <- windows.ShellExecute(0, verb, file, nil, nil, windows.SW_SHOWNORMAL)
	}()
	return <-errc
}

// Both desktop builds register claude://, including the packaged app whose handler has no shell command.
func claudeDesktopLinkRegistered() bool {
	k, err := registry.OpenKey(registry.CLASSES_ROOT, "claude", registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	_, _, err = k.GetStringValue("URL Protocol")
	k.Close()
	return err == nil && (assocString("claude", assocStrAppID) != "" || assocString("claude", assocStrCommand) != "")
}

func openPlatformSessionLink(ctx context.Context, link string) error {
	return openSessionLink(ctx, link, claudeDesktopLinkRegistered, shellOpen)
}
