//go:build windows

package wincontrol

// platform_windows.go is the real Windows runtime: UI Automation over COM for semantic trees and screen snapshots,
// Win32 SendInput for mouse and keyboard input, input-desktop, session and screensaver probes for lock and secure
// desktop detection, full process image and window inspection for protected apps, and low-level mouse and keyboard
// hooks for physical human-input preemption.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	coInitApartmentThreaded = 0x2
	clsCtxInprocServer      = 0x1
	vtEmpty                 = 0
	vtI2                    = 2
	vtI4                    = 3
	vtR4                    = 4
	vtR8                    = 5
	vtBSTR                  = 8
	vtBool                  = 11
	vtUI2                   = 18
	vtUI4                   = 19
	vtArray                 = 0x2000

	desktopReadObjects   = 0x0001
	uoiName              = 2
	spiGetScreenSaverRun = 0x0072
	smXVirtualScreen     = 76
	smYVirtualScreen     = 77
	smCXVirtualScreen    = 78
	smCYVirtualScreen    = 79
	smCMonitors          = 80

	whKeyboardLL        = 13
	whMouseLL           = 14
	llkhfInjected       = 0x10
	llkhfLowerILInject  = 0x02
	llmhfInjected       = 0x01
	llmhfLowerILInject  = 0x02
	wmQuit              = 0x0012
	pmNoRemove          = 0x0000
	wtsCurrentSession   = 0xFFFFFFFF
	wtsConnectStateCls  = 8
	wtsSessionInfoExCls = 25
	wtsActive           = 0
	wtsSessionLocked    = 0
	wtsSessionUnlocked  = 1

	uiaMaxDepth        = 48
	uiaMaxVisits       = 1200
	uiaMaxReadDuration = 3 * time.Second
	windowsMaxWindows  = 128
	windowsMaxApps     = 64
)

// UIA COM interface vtable indexes (IUnknown occupies 0..2).
const (
	comReleaseIndex                = 2
	uiaAutomationElementFromHandle = 6
	uiaAutomationControlViewWalker = 14
	uiaElementFindAll              = 6
	uiaElementGetPropertyValue     = 10
	uiaWalkerGetFirstChild         = 4
	uiaWalkerGetNextSibling        = 6
	uiaArrayLength                 = 3
	uiaArrayGetElement             = 4
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	ole32    = windows.NewLazySystemDLL("ole32.dll")
	oleaut32 = windows.NewLazySystemDLL("oleaut32.dll")
	wtsapi32 = windows.NewLazySystemDLL("wtsapi32.dll")

	procCoInitializeEx             = ole32.NewProc("CoInitializeEx")
	procCoUninitialize             = ole32.NewProc("CoUninitialize")
	procCoCreateInstance           = ole32.NewProc("CoCreateInstance")
	procSysFreeString              = oleaut32.NewProc("SysFreeString")
	procVariantClear               = oleaut32.NewProc("VariantClear")
	procSafeArrayAccessData        = oleaut32.NewProc("SafeArrayAccessData")
	procSafeArrayUnaccessData      = oleaut32.NewProc("SafeArrayUnaccessData")
	procSendInput                  = user32.NewProc("SendInput")
	procMapVirtualKeyW             = user32.NewProc("MapVirtualKeyW")
	procGetSystemMetrics           = user32.NewProc("GetSystemMetrics")
	procGetWindowTextW             = user32.NewProc("GetWindowTextW")
	procGetWindowRect              = user32.NewProc("GetWindowRect")
	procGetDpiForWindow            = user32.NewProc("GetDpiForWindow")
	procOpenInputDesktop           = user32.NewProc("OpenInputDesktop")
	procCloseDesktop               = user32.NewProc("CloseDesktop")
	procGetUserObjectInformationW  = user32.NewProc("GetUserObjectInformationW")
	procSystemParametersInfoW      = user32.NewProc("SystemParametersInfoW")
	procSetWindowsHookExW          = user32.NewProc("SetWindowsHookExW")
	procUnhookWindowsHookEx        = user32.NewProc("UnhookWindowsHookEx")
	procCallNextHookEx             = user32.NewProc("CallNextHookEx")
	procGetMessageW                = user32.NewProc("GetMessageW")
	procPeekMessageW               = user32.NewProc("PeekMessageW")
	procPostThreadMessageW         = user32.NewProc("PostThreadMessageW")
	procSetProcessDPIAware         = user32.NewProc("SetProcessDPIAware")
	procSetProcessDpiAwarenessCtx  = user32.NewProc("SetProcessDpiAwarenessContext")
	procWTSQuerySessionInformation = wtsapi32.NewProc("WTSQuerySessionInformationW")
	procWTSFreeMemory              = wtsapi32.NewProc("WTSFreeMemory")

	lowLevelMouseHookCallback    = syscall.NewCallback(lowLevelMouseHookProc)
	lowLevelKeyboardHookCallback = syscall.NewCallback(lowLevelKeyboardHookProc)
	enumWindowsCallback          = syscall.NewCallback(enumWindowsProc)
)

type comGUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

var (
	clsidCUIAutomation = comGUID{Data1: 0xff48dba4, Data2: 0x60ef, Data3: 0x4201,
		Data4: [8]byte{0xaa, 0x87, 0x54, 0x10, 0x3e, 0xef, 0x59, 0x4e}}
	iidIUIAutomation = comGUID{Data1: 0x30cbe57d, Data2: 0xd9d0, Data3: 0x452a,
		Data4: [8]byte{0xab, 0x13, 0x7a, 0xc5, 0xac, 0x48, 0x25, 0xee}}
)

type comVariant struct {
	VT   uint16
	R1   uint16
	R2   uint16
	R3   uint16
	Data [2]uintptr
}

type comSafeArray struct {
	Dims        uint16
	Features    uint16
	ElementSize uint32
	Locks       uint32
	_           uint32
	Data        uintptr
	Elements    uint32
}

type windowsPlatform struct{}

func newDefaultPlatform() platform { return &windowsPlatform{} }

// pointerFromUintptr reinterprets an address-sized integer returned by a Win32 or COM call as a pointer without a
// direct uintptr-to-unsafe.Pointer conversion.
func pointerFromUintptr(v uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&v))
}

var dpiAwareOnce sync.Once

func ensureDPIAware() {
	dpiAwareOnce.Do(func() {
		if procSetProcessDpiAwarenessCtx.Find() == nil {
			// DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 is -4.
			_, _, _ = procSetProcessDpiAwarenessCtx.Call(^uintptr(3))
			return
		}
		_, _, _ = procSetProcessDPIAware.Call()
	})
}

func sysMetric(index int) int {
	r, _, _ := procGetSystemMetrics.Call(uintptr(index))
	return int(int32(uint32(r)))
}

func interactiveSession() bool {
	var session uint32
	if err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session); err != nil {
		return false
	}
	if session == 0 {
		return false
	}
	ensureDPIAware()
	if sysMetric(smCMonitors) <= 0 {
		return false
	}
	return sysMetric(smCXVirtualScreen) > 0 && sysMetric(smCYVirtualScreen) > 0
}

func (p *windowsPlatform) capabilities(ctx context.Context) capabilities {
	if err := nonNilContext(ctx).Err(); err != nil {
		return capabilities{Available: false, DisplayBackend: "unavailable", Accessibility: "missing", Consent: "unavailable", LastError: err.Error()}
	}
	if !interactiveSession() {
		return capabilities{
			Available:      false,
			DisplayBackend: "unavailable",
			Accessibility:  "missing",
			Consent:        "unavailable",
			LastError:      "no interactive Windows desktop session",
		}
	}
	return capabilities{
		Available:      true,
		DisplayBackend: "windows-uia",
		Accessibility:  "granted",
		Consent:        "not_required",
	}
}

func (p *windowsPlatform) Lock(ctx context.Context) (lockState, error) {
	if err := nonNilContext(ctx).Err(); err != nil {
		return lockState{}, err
	}
	if !interactiveSession() {
		return lockState{}, fmt.Errorf("%w: no interactive Windows desktop session", errUnavailable)
	}
	var running int32
	spiOK, _, _ := procSystemParametersInfoW.Call(spiGetScreenSaverRun, 0, uintptr(unsafe.Pointer(&running)), 0)
	if spiOK == 0 {
		return lockState{Known: false}, nil
	}
	if running != 0 {
		return lockState{Locked: true, Known: true, Reason: "screen saver is running"}, nil
	}
	desktop, err := openInputDesktopName()
	if err != nil {
		return lockState{Locked: true, Known: true, Reason: "secure desktop or input desktop is unavailable"}, nil
	}
	if !strings.EqualFold(desktop, "Default") {
		return lockState{Locked: true, Known: true, Reason: "secure desktop is active"}, nil
	}
	state, stateOK := wtsConnectState()
	if !stateOK {
		return lockState{Known: false}, nil
	}
	if state != wtsActive {
		return lockState{Locked: true, Known: true, Reason: "session is locked or disconnected"}, nil
	}
	flags, flagsOK := wtsSessionFlags()
	if !flagsOK {
		return lockState{Known: false}, nil
	}
	if flags != wtsSessionUnlocked {
		return lockState{Locked: true, Known: true, Reason: "session is locked"}, nil
	}
	return lockState{Known: true}, nil
}

func openInputDesktopName() (string, error) {
	h, _, callErr := procOpenInputDesktop.Call(0, 0, desktopReadObjects)
	if h == 0 {
		return "", fmt.Errorf("OpenInputDesktop failed: %v", callErr)
	}
	defer procCloseDesktop.Call(h)
	buf := make([]uint16, 256)
	var needed uint32
	r, _, callErr := procGetUserObjectInformationW.Call(h, uoiName,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)*2), uintptr(unsafe.Pointer(&needed)))
	if r == 0 {
		return "", fmt.Errorf("GetUserObjectInformationW failed: %v", callErr)
	}
	n := int(needed / 2)
	if n > len(buf) {
		n = len(buf)
	}
	if n > 0 && buf[n-1] == 0 {
		n--
	}
	return windows.UTF16ToString(buf[:n]), nil
}

func wtsConnectState() (uint32, bool) {
	var buf uintptr
	var size uint32
	r, _, _ := procWTSQuerySessionInformation.Call(0, uintptr(wtsCurrentSession), wtsConnectStateCls,
		uintptr(unsafe.Pointer(&buf)), uintptr(unsafe.Pointer(&size)))
	if r == 0 || buf == 0 {
		if buf != 0 {
			procWTSFreeMemory.Call(buf)
		}
		return 0, false
	}
	defer procWTSFreeMemory.Call(buf)
	if size < 4 {
		return 0, false
	}
	return *(*uint32)(pointerFromUintptr(buf)), true
}

type wtsInfoExLevel1 struct {
	SessionID    uint32
	SessionState uint32
	SessionFlags int32
}

type wtsInfoEx struct {
	Level uint32
	_     uint32
	Data  wtsInfoExLevel1
}

func wtsSessionFlags() (int32, bool) {
	var buf uintptr
	var size uint32
	r, _, _ := procWTSQuerySessionInformation.Call(0, uintptr(wtsCurrentSession), wtsSessionInfoExCls,
		uintptr(unsafe.Pointer(&buf)), uintptr(unsafe.Pointer(&size)))
	if r == 0 || buf == 0 {
		if buf != 0 {
			procWTSFreeMemory.Call(buf)
		}
		return 0, false
	}
	defer procWTSFreeMemory.Call(buf)
	if size < 20 {
		return 0, false
	}
	info := (*wtsInfoEx)(pointerFromUintptr(buf))
	if info.Level != 1 {
		return 0, false
	}
	if info.Data.SessionState != wtsActive {
		return wtsSessionLocked, true
	}
	return info.Data.SessionFlags, true
}

type winPoint struct {
	X int32
	Y int32
}

type winRect struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

type winWindowIdentity struct {
	hwnd      uintptr
	pid       int
	imagePath string
	title     string
	className string
}

type enumWindowsState struct {
	windows   []winWindowIdentity
	cache     map[uint32]string
	truncated bool
}

var (
	enumWindowsMu sync.Mutex
	enumState     enumWindowsState
)

func enumWindowsProc(hwnd uintptr, lParam uintptr) uintptr {
	_ = lParam
	if !windows.IsWindowVisible(windows.HWND(hwnd)) {
		return 1
	}
	id := inspectWindowWithCache(hwnd, enumState.cache)
	if id.pid == 0 && id.title == "" && id.className == "" {
		return 1
	}
	if len(enumState.windows) >= windowsMaxWindows {
		enumState.truncated = true
		return 0
	}
	enumState.windows = append(enumState.windows, id)
	return 1
}

func enumerateVisibleWindows() ([]winWindowIdentity, error) {
	enumWindowsMu.Lock()
	defer enumWindowsMu.Unlock()
	enumState = enumWindowsState{cache: map[uint32]string{}}
	if err := windows.EnumWindows(enumWindowsCallback, nil); err != nil {
		enumState = enumWindowsState{}
		return nil, fmt.Errorf("window enumeration failed: %w", err)
	}
	if enumState.truncated {
		enumState = enumWindowsState{}
		return nil, fmt.Errorf("window enumeration truncated: more than %d windows", windowsMaxWindows)
	}
	out := append([]winWindowIdentity(nil), enumState.windows...)
	enumState = enumWindowsState{}
	return out, nil
}

func inspectWindowWithCache(hwnd uintptr, cache map[uint32]string) winWindowIdentity {
	var pid uint32
	_, _ = windows.GetWindowThreadProcessId(windows.HWND(hwnd), &pid)
	imagePath := ""
	if cache != nil {
		if cached, ok := cache[pid]; ok {
			imagePath = cached
		} else {
			imagePath = processImagePath(pid)
			cache[pid] = imagePath
		}
	} else {
		imagePath = processImagePath(pid)
	}
	return winWindowIdentity{
		hwnd:      hwnd,
		pid:       int(pid),
		imagePath: imagePath,
		title:     windowText(hwnd),
		className: windowClass(hwnd),
	}
}

func processImagePath(pid uint32) string {
	if pid == 0 {
		return ""
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil || handle == 0 {
		return ""
	}
	defer windows.CloseHandle(handle)
	buf := make([]uint16, 1024)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(handle, 0, &buf[0], &size); err != nil || size == 0 {
		return ""
	}
	if int(size) > len(buf) {
		size = uint32(len(buf))
	}
	return windows.UTF16ToString(buf[:size])
}

func windowText(hwnd uintptr) string {
	buf := make([]uint16, 512)
	n, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	if int(n) >= len(buf) {
		n = uintptr(len(buf) - 1)
	}
	return windows.UTF16ToString(buf[:n])
}

func windowClass(hwnd uintptr) string {
	buf := make([]uint16, 256)
	n, err := windows.GetClassName(windows.HWND(hwnd), &buf[0], int32(len(buf)))
	if err != nil || n <= 0 {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

func windowGeometry(hwnd uintptr) *proto.PersonaControlWindow {
	var rect winRect
	r, _, _ := procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&rect)))
	if r == 0 {
		return nil
	}
	width := rect.Right - rect.Left
	height := rect.Bottom - rect.Top
	if width < 0 {
		width = 0
	}
	if height < 0 {
		height = 0
	}
	scale := 1.0
	if procGetDpiForWindow.Find() == nil {
		if dpi, _, _ := procGetDpiForWindow.Call(hwnd); dpi > 0 {
			scale = float64(dpi) / 96.0
		}
	}
	return &proto.PersonaControlWindow{
		X:      float64(rect.Left),
		Y:      float64(rect.Top),
		Width:  float64(width),
		Height: float64(height),
		Scale:  scale,
	}
}

func windowDisplayName(id winWindowIdentity) string {
	base := windowsBaseName(id.imagePath)
	if base == "" {
		base = strings.TrimSpace(id.title)
	}
	if base == "" {
		base = "window"
	}
	if isProtectedWindowsWindow(base, id.imagePath, id.title, id.className) &&
		!isProtectedWindowsWindow(base, "", id.title, "") {
		if id.imagePath != "" && isProtectedWindowsApp(base, id.imagePath) {
			return id.imagePath
		}
		if id.className != "" {
			return id.className
		}
		return id.imagePath
	}
	return base
}

func (p *windowsPlatform) Screen(ctx context.Context) (screenSnapshot, error) {
	ctx = nonNilContext(ctx)
	if err := ctx.Err(); err != nil {
		return screenSnapshot{}, err
	}
	if !interactiveSession() {
		return screenSnapshot{}, fmt.Errorf("%w: no interactive Windows desktop session", errUnavailable)
	}
	windowsList, err := enumerateVisibleWindows()
	if err != nil {
		return screenSnapshot{}, fmt.Errorf("%w: %v", errUnavailable, err)
	}
	foreground := uintptr(windows.GetForegroundWindow())
	snapshot := screenSnapshot{}
	appIndex := map[int]int{}
	for z := range windowsList {
		if err := ctx.Err(); err != nil {
			return screenSnapshot{}, err
		}
		id := windowsList[z]
		if len(snapshot.Apps) >= windowsMaxApps && appIndex[id.pid] == 0 {
			return screenSnapshot{}, fmt.Errorf("%w: screen snapshot truncated: more than %d applications", errUnavailable, windowsMaxApps)
		}
		name := windowDisplayName(id)
		var bounds *proto.PersonaControlScreenRect
		if geometry := windowGeometry(id.hwnd); geometry != nil {
			bounds = &proto.PersonaControlScreenRect{
				X:      geometry.X,
				Y:      geometry.Y,
				Width:  geometry.Width,
				Height: geometry.Height,
			}
		}
		zIndex := z
		onScreen := true
		snapshot.Windows = append(snapshot.Windows, proto.PersonaControlScreenWindow{
			WindowID: int(id.hwnd),
			AppName:  name,
			Title:    id.title,
			PID:      id.pid,
			OnScreen: onScreen,
			Bounds:   bounds,
			Layer:    0,
			ZIndex:   &zIndex,
		})
		idx, ok := appIndex[id.pid]
		if !ok {
			idx = len(snapshot.Apps)
			appIndex[id.pid] = idx + 1
			snapshot.Apps = append(snapshot.Apps, proto.PersonaControlScreenApp{
				Name:    name,
				Bundle:  name,
				PID:     id.pid,
				Running: true,
				Active:  id.hwnd == foreground,
			})
			continue
		}
		if id.hwnd == foreground {
			snapshot.Apps[idx-1].Active = true
		}
	}
	return snapshot, nil
}

func (p *windowsPlatform) Input(ctx context.Context) (inputBackend, error) {
	if err := nonNilContext(ctx).Err(); err != nil {
		return nil, err
	}
	if !interactiveSession() {
		return nil, fmt.Errorf("%w: no interactive Windows desktop session", errUnavailable)
	}
	return newWindowsInputBackend(p.inputGuard), nil
}

func (p *windowsPlatform) inputGuard() error {
	lock, err := p.Lock(context.Background())
	if err != nil {
		if errors.Is(err, errUnavailable) {
			return actionErr(codeUnavailable, err.Error())
		}
		return actionErr(codeProtected, "screen lock state could not be verified")
	}
	if !lock.Known {
		return actionErr(codeProtected, "screen lock state could not be verified")
	}
	if lock.Locked {
		reason := lock.Reason
		if reason == "" {
			reason = "screen is locked"
		}
		return actionErr(codeProtected, reason)
	}
	snapshot, err := p.Screen(context.Background())
	if err != nil {
		if errors.Is(err, errUnavailable) {
			return actionErr(codeUnavailable, "protected screen could not be verified")
		}
		return actionErr(codeProtected, "protected screen could not be verified")
	}
	if protected, reason := screenProtected(snapshot); protected {
		return actionErr(codeProtected, reason)
	}
	return nil
}

func (p *windowsPlatform) Tree(ctx context.Context, t target) (treeSnapshot, error) {
	ctx = nonNilContext(ctx)
	if err := ctx.Err(); err != nil {
		return treeSnapshot{}, err
	}
	if !interactiveSession() {
		return treeSnapshot{}, fmt.Errorf("%w: no interactive Windows desktop session", errUnavailable)
	}
	id, err := resolveTargetWindow(t)
	if err != nil {
		return treeSnapshot{}, err
	}
	if isProtectedWindowsWindow(windowsBaseName(id.imagePath), id.imagePath, id.title, id.className) {
		return treeSnapshot{}, errProtected
	}
	type treeResult struct {
		snapshot treeSnapshot
		err      error
	}
	resultCh := make(chan treeResult, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		snapshot, readErr := readUIATree(ctx, id)
		resultCh <- treeResult{snapshot: snapshot, err: readErr}
	}()
	select {
	case res := <-resultCh:
		return res.snapshot, res.err
	case <-ctx.Done():
		return treeSnapshot{}, ctx.Err()
	}
}

func resolveTargetWindow(t target) (winWindowIdentity, error) {
	if t.WindowID != 0 {
		hwnd := uintptr(t.WindowID)
		if !windows.IsWindow(windows.HWND(hwnd)) {
			return winWindowIdentity{}, fmt.Errorf("%w: target window was not found", errUnavailable)
		}
		id := inspectWindowWithCache(hwnd, map[uint32]string{})
		if t.PID != 0 && id.pid != t.PID {
			return winWindowIdentity{}, fmt.Errorf("%w: target window does not match the requested pid", errUnavailable)
		}
		if t.App != "" && !windowMatchesApp(id, t.App) {
			return winWindowIdentity{}, fmt.Errorf("%w: target window does not match the requested app", errUnavailable)
		}
		return id, nil
	}
	list, err := enumerateVisibleWindows()
	if err != nil {
		return winWindowIdentity{}, fmt.Errorf("%w: %v", errUnavailable, err)
	}
	foreground := uintptr(windows.GetForegroundWindow())
	var fallback *winWindowIdentity
	for i := range list {
		id := list[i]
		if t.PID != 0 && id.pid != t.PID {
			continue
		}
		if t.App != "" && !windowMatchesApp(id, t.App) {
			continue
		}
		if id.hwnd == foreground {
			return id, nil
		}
		if fallback == nil {
			copy := id
			fallback = &copy
		}
	}
	if fallback != nil {
		return *fallback, nil
	}
	return winWindowIdentity{}, fmt.Errorf("%w: no window matches the target", errUnavailable)
}

func windowMatchesApp(id winWindowIdentity, want string) bool {
	want = strings.ToLower(strings.TrimSpace(want))
	if want == "" {
		return true
	}
	base := windowDisplayName(id)
	candidates := []string{
		base,
		strings.TrimSuffix(base, ".exe"),
		windowsBaseName(id.imagePath),
		strings.TrimSuffix(windowsBaseName(id.imagePath), ".exe"),
		id.title,
		id.className,
	}
	for _, candidate := range candidates {
		lower := strings.ToLower(strings.TrimSpace(candidate))
		if lower == "" {
			continue
		}
		if lower == want || strings.Contains(lower, want) || strings.Contains(want, lower) {
			return true
		}
	}
	return false
}

// ---- COM and UI Automation ----

type uiaReader struct {
	ctx      context.Context
	walker   uintptr
	deadline time.Time
	visits   int
}

func readUIATree(ctx context.Context, id winWindowIdentity) (treeSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return treeSnapshot{}, err
	}
	hr, _, _ := procCoInitializeEx.Call(0, coInitApartmentThreaded)
	if int32(uint32(hr)) < 0 {
		return treeSnapshot{}, fmt.Errorf("%w: COM initialization failed", errUnavailable)
	}
	defer procCoUninitialize.Call()

	var automation uintptr
	hr, _, _ = procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidCUIAutomation)), 0, clsCtxInprocServer,
		uintptr(unsafe.Pointer(&iidIUIAutomation)), uintptr(unsafe.Pointer(&automation)))
	if int32(uint32(hr)) < 0 || automation == 0 {
		return treeSnapshot{}, fmt.Errorf("%w: UI Automation is unavailable", errUnavailable)
	}
	defer comRelease(automation)

	var element uintptr
	if _, err := comCall(automation, uiaAutomationElementFromHandle, id.hwnd, uintptr(unsafe.Pointer(&element))); err != nil || element == 0 {
		return treeSnapshot{}, fmt.Errorf("%w: UI Automation could not resolve the target window", errUnavailable)
	}
	defer comRelease(element)

	var walker uintptr
	if _, err := comCall(automation, uiaAutomationControlViewWalker, uintptr(unsafe.Pointer(&walker))); err != nil || walker == 0 {
		return treeSnapshot{}, fmt.Errorf("%w: UI Automation tree walker is unavailable", errUnavailable)
	}
	defer comRelease(walker)

	reader := &uiaReader{ctx: ctx, walker: walker, deadline: time.Now().Add(uiaMaxReadDuration)}
	roots, err := reader.readNode(element, 0, false)
	if err != nil {
		return treeSnapshot{}, err
	}
	if len(roots) == 0 {
		return treeSnapshot{}, fmt.Errorf("%w: UI Automation tree has no interactive elements for the target", errUnavailable)
	}
	app := windowsBaseName(id.imagePath)
	if app == "" {
		app = strings.TrimSpace(id.title)
	}
	return treeSnapshot{
		App:      app,
		PID:      id.pid,
		WindowID: int(id.hwnd),
		Window:   windowGeometry(id.hwnd),
		Roots:    roots,
	}, nil
}

func (r *uiaReader) readNode(elem uintptr, depth int, secureAncestor bool) ([]rawNode, error) {
	if elem == 0 {
		return nil, nil
	}
	if err := r.ctx.Err(); err != nil {
		return nil, err
	}
	if depth > uiaMaxDepth || r.visits >= uiaMaxVisits || time.Now().After(r.deadline) {
		return nil, nil
	}
	r.visits++
	controlType := uiaIntProperty(elem, uiaControlTypePropertyID)
	isPassword := uiaBoolProperty(elem, uiaIsPasswordPropertyID)
	enabled := uiaBoolProperty(elem, uiaIsEnabledPropertyID)
	focused := uiaBoolProperty(elem, uiaHasKeyboardFocusPropertyID)
	roleRaw := uiaRoleForControlType(controlType)
	if isPassword {
		roleRaw = "password text"
	}
	secureSelf := isPassword || roleHasPassword(roleRaw)
	secure := secureAncestor || secureSelf
	name, identifier, help := "", "", ""
	if !secure {
		name = uiaStringProperty(elem, uiaNamePropertyID)
		identifier = uiaStringProperty(elem, uiaAutomationIDPropertyID)
		help = uiaStringProperty(elem, uiaHelpTextPropertyID)
	}
	x, y, width, height := uiaBoundingRect(elem)
	children, err := r.readChildren(elem, depth+1, secure)
	if err != nil {
		return nil, err
	}
	if !uiaRoleInteractive(roleRaw) {
		return children, nil
	}
	return []rawNode{{
		Role:        roleRaw,
		Name:        name,
		Description: help,
		Identifier:  identifier,
		Enabled:     enabled,
		Focused:     focused,
		Secure:      secure,
		X:           x,
		Y:           y,
		Width:       width,
		Height:      height,
		Children:    children,
	}}, nil
}

func (r *uiaReader) readChildren(elem uintptr, depth int, secure bool) ([]rawNode, error) {
	var child uintptr
	if _, err := comCall(r.walker, uiaWalkerGetFirstChild, elem, uintptr(unsafe.Pointer(&child))); err != nil || child == 0 {
		return nil, nil
	}
	var out []rawNode
	for child != 0 {
		if err := r.ctx.Err(); err != nil {
			comRelease(child)
			return nil, err
		}
		if r.visits >= uiaMaxVisits || depth > uiaMaxDepth || time.Now().After(r.deadline) {
			comRelease(child)
			break
		}
		nodes, err := r.readNode(child, depth, secure)
		if err != nil {
			comRelease(child)
			return nil, err
		}
		out = append(out, nodes...)
		var next uintptr
		_, nextErr := comCall(r.walker, uiaWalkerGetNextSibling, child, uintptr(unsafe.Pointer(&next)))
		comRelease(child)
		if nextErr != nil {
			next = 0
		}
		child = next
	}
	return out, nil
}

func comCall(obj uintptr, index int, args ...uintptr) (uintptr, error) {
	if obj == 0 {
		return 0, errors.New("nil COM object")
	}
	vtable := *(*uintptr)(pointerFromUintptr(obj))
	if vtable == 0 {
		return 0, errors.New("nil COM vtable")
	}
	offset := uintptr(index) * unsafe.Sizeof(uintptr(0))
	fn := *(*uintptr)(pointerFromUintptr(vtable + offset))
	if fn == 0 {
		return 0, errors.New("nil COM method")
	}
	callArgs := make([]uintptr, 0, len(args)+1)
	callArgs = append(callArgs, obj)
	callArgs = append(callArgs, args...)
	r1, _, _ := syscall.SyscallN(fn, callArgs...)
	if int32(uint32(r1)) < 0 {
		return r1, fmt.Errorf("COM HRESULT 0x%08x", uint32(r1))
	}
	return r1, nil
}

func comRelease(obj uintptr) {
	if obj == 0 {
		return
	}
	vtable := *(*uintptr)(pointerFromUintptr(obj))
	if vtable == 0 {
		return
	}
	fn := *(*uintptr)(pointerFromUintptr(vtable + comReleaseIndex*unsafe.Sizeof(uintptr(0))))
	if fn == 0 {
		return
	}
	_, _, _ = syscall.SyscallN(fn, obj)
}

func uiaPropertyVariant(elem uintptr, propID uint32) (comVariant, bool) {
	var v comVariant
	if _, err := comCall(elem, uiaElementGetPropertyValue, uintptr(propID), uintptr(unsafe.Pointer(&v))); err != nil {
		variantClear(&v)
		return comVariant{}, false
	}
	return v, true
}

func variantClear(v *comVariant) {
	if v == nil || v.VT == vtEmpty {
		return
	}
	_, _, _ = procVariantClear.Call(uintptr(unsafe.Pointer(v)))
	*v = comVariant{}
}

func variantTakeString(v *comVariant) string {
	if v.VT != vtBSTR || v.Data[0] == 0 {
		return ""
	}
	p := v.Data[0]
	s := windows.UTF16PtrToString((*uint16)(pointerFromUintptr(p)))
	_, _, _ = procSysFreeString.Call(p)
	v.VT = vtEmpty
	v.Data[0] = 0
	return s
}

func variantInt(v *comVariant) int {
	switch v.VT {
	case vtI2:
		return int(int16(uint16(v.Data[0])))
	case vtUI2:
		return int(uint16(v.Data[0]))
	case vtI4:
		return int(int32(uint32(v.Data[0])))
	case vtUI4:
		return int(uint32(v.Data[0]))
	case vtBool:
		if int16(uint16(v.Data[0])) != 0 {
			return 1
		}
		return 0
	case vtR8:
		return int(math.Round(math.Float64frombits(uint64(v.Data[0]))))
	case vtR4:
		return int(math.Round(float64(math.Float32frombits(uint32(v.Data[0])))))
	default:
		return 0
	}
}

func uiaStringProperty(elem uintptr, propID uint32) string {
	v, ok := uiaPropertyVariant(elem, propID)
	if !ok {
		return ""
	}
	defer variantClear(&v)
	return variantTakeString(&v)
}

func uiaIntProperty(elem uintptr, propID uint32) int {
	v, ok := uiaPropertyVariant(elem, propID)
	if !ok {
		return 0
	}
	defer variantClear(&v)
	return variantInt(&v)
}

func uiaBoolProperty(elem uintptr, propID uint32) bool {
	return uiaIntProperty(elem, propID) != 0
}

func uiaBoundingRect(elem uintptr) (int, int, int, int) {
	v, ok := uiaPropertyVariant(elem, uiaBoundingRectanglePropertyID)
	if !ok {
		return 0, 0, 0, 0
	}
	defer variantClear(&v)
	if v.Data[0] == 0 {
		return 0, 0, 0, 0
	}
	if v.VT != vtArray|vtR8 && v.VT != vtArray|vtR4 {
		return 0, 0, 0, 0
	}
	arr := v.Data[0]
	sa := (*comSafeArray)(pointerFromUintptr(arr))
	if sa.Elements < 4 {
		return 0, 0, 0, 0
	}
	var data uintptr
	hr, _, _ := procSafeArrayAccessData.Call(arr, uintptr(unsafe.Pointer(&data)))
	if int32(uint32(hr)) < 0 || data == 0 {
		return 0, 0, 0, 0
	}
	defer procSafeArrayUnaccessData.Call(arr)
	var left, top, width, height float64
	if v.VT == vtArray|vtR8 {
		vals := (*[4]float64)(pointerFromUintptr(data))
		left, top, width, height = vals[0], vals[1], vals[2], vals[3]
	} else {
		vals := (*[4]float32)(pointerFromUintptr(data))
		left, top, width, height = float64(vals[0]), float64(vals[1]), float64(vals[2]), float64(vals[3])
	}
	return int(math.Round(left)), int(math.Round(top)), int(math.Round(width)), int(math.Round(height))
}

// ---- SendInput ----

type windowsInputBackend struct {
	mu          sync.Mutex
	guard       func() error
	heldKeys    map[string]bool
	heldButtons map[string]bool
	closed      bool
}

func newWindowsInputBackend(guard func() error) *windowsInputBackend {
	return &windowsInputBackend{
		guard:       guard,
		heldKeys:    map[string]bool{},
		heldButtons: map[string]bool{},
	}
}

func (b *windowsInputBackend) checkGuardLocked() error {
	if b.guard == nil {
		return nil
	}
	if err := b.guard(); err != nil {
		b.releaseAllLocked()
		return err
	}
	return nil
}

func (b *windowsInputBackend) releaseAllLocked() error {
	var firstErr error
	buttons := make([]string, 0, len(b.heldButtons))
	for button := range b.heldButtons {
		buttons = append(buttons, button)
	}
	sort.Strings(buttons)
	for _, button := range buttons {
		flags, ok := mouseButtonFlags(button, false)
		if ok {
			if err := sendWinInputs([]winInput{newMouseInput(0, 0, 0, flags)}); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		delete(b.heldButtons, button)
	}
	keys := make([]string, 0, len(b.heldKeys))
	for key := range b.heldKeys {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if ks, ok := keyMapping(key); ok {
			if err := sendKeyEvent(ks, false); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		delete(b.heldKeys, key)
	}
	return firstErr
}

func (b *windowsInputBackend) Key(ctx context.Context, key string, down bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if b.closed {
		return errUnavailable
	}
	if down {
		if err := b.checkGuardLocked(); err != nil {
			return err
		}
	}
	ks, ok := keyMapping(key)
	if !ok {
		return actionErr(codeInvalidRequest, "unknown key: "+key)
	}
	if err := sendKeyEvent(ks, down); err != nil {
		_ = b.releaseAllLocked()
		return err
	}
	if down {
		b.heldKeys[strings.ToLower(strings.TrimSpace(key))] = true
	} else {
		delete(b.heldKeys, strings.ToLower(strings.TrimSpace(key)))
	}
	return nil
}

func (b *windowsInputBackend) TypeText(ctx context.Context, text string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if b.closed {
		return errUnavailable
	}
	if err := b.checkGuardLocked(); err != nil {
		return err
	}
	if err := sendUnicodeText(text); err != nil {
		_ = b.releaseAllLocked()
		return err
	}
	return nil
}

func (b *windowsInputBackend) Move(ctx context.Context, x, y int) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if b.closed {
		return errUnavailable
	}
	if err := b.checkGuardLocked(); err != nil {
		return err
	}
	screen := currentVirtualScreen()
	nx, ny, ok := normalizeAbsoluteMouse(x, y, screen)
	if !ok {
		return actionErr(codeUnavailable, "virtual screen has zero size")
	}
	flags := uint32(winMouseEventMove | winMouseEventAbsolute | winMouseEventVirtualDesk)
	if err := sendWinInputs([]winInput{newMouseInput(nx, ny, 0, flags)}); err != nil {
		_ = b.releaseAllLocked()
		return err
	}
	return nil
}

func (b *windowsInputBackend) Button(ctx context.Context, button string, down bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if b.closed {
		return errUnavailable
	}
	if down {
		if err := b.checkGuardLocked(); err != nil {
			return err
		}
	}
	canonical, ok := canonicalButton(button)
	if !ok {
		return actionErr(codeInvalidRequest, "unknown button")
	}
	flags, ok := mouseButtonFlags(canonical, down)
	if !ok {
		return actionErr(codeInvalidRequest, "unknown button")
	}
	if err := sendWinInputs([]winInput{newMouseInput(0, 0, 0, flags)}); err != nil {
		_ = b.releaseAllLocked()
		return err
	}
	if down {
		b.heldButtons[canonical] = true
	} else {
		delete(b.heldButtons, canonical)
	}
	return nil
}

func (b *windowsInputBackend) Scroll(ctx context.Context, direction string, amount int) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if b.closed {
		return errUnavailable
	}
	if err := b.checkGuardLocked(); err != nil {
		return err
	}
	delta := int32(amount * winWheelDelta)
	var flags uint32
	var data int32
	switch strings.ToLower(strings.TrimSpace(direction)) {
	case "up":
		flags, data = winMouseEventWheel, delta
	case "down":
		flags, data = winMouseEventWheel, -delta
	case "right":
		flags, data = winMouseEventHWheel, delta
	case "left":
		flags, data = winMouseEventHWheel, -delta
	default:
		return actionErr(codeInvalidRequest, "scroll requires direction up, down, left or right")
	}
	if err := sendWinInputs([]winInput{newMouseInput(0, 0, uint32(data), flags)}); err != nil {
		_ = b.releaseAllLocked()
		return err
	}
	return nil
}

func (b *windowsInputBackend) Close(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil
	}
	b.closed = true
	_ = b.releaseAllLocked()
	return nil
}

func mouseButtonFlags(button string, down bool) (uint32, bool) {
	switch button {
	case "left":
		if down {
			return winMouseEventLeftDown, true
		}
		return winMouseEventLeftUp, true
	case "right":
		if down {
			return winMouseEventRightDown, true
		}
		return winMouseEventRightUp, true
	case "middle":
		if down {
			return winMouseEventMiddleDown, true
		}
		return winMouseEventMiddleUp, true
	default:
		return 0, false
	}
}

func sendWinInputs(inputs []winInput) error {
	if len(inputs) == 0 {
		return nil
	}
	r, _, callErr := procSendInput.Call(uintptr(len(inputs)), uintptr(unsafe.Pointer(&inputs[0])), unsafe.Sizeof(winInput{}))
	runtime.KeepAlive(inputs)
	if int(r) != len(inputs) {
		if callErr != nil {
			return fmt.Errorf("SendInput failed: %w", callErr)
		}
		return errors.New("SendInput was blocked or partially delivered")
	}
	return nil
}

func sendKeyEvent(ks keyStroke, down bool) error {
	scan, _, _ := procMapVirtualKeyW.Call(uintptr(ks.VK), 0)
	flags := uint32(0)
	if !down {
		flags |= winKeyEventKeyUp
	}
	if ks.Extended {
		flags |= winKeyEventExtendedKey
	}
	return sendWinInputs([]winInput{newKeyInput(ks.VK, uint16(scan), flags)})
}

func sendUnicodeText(text string) error {
	units := utf16.Encode([]rune(text))
	if len(units) == 0 {
		return nil
	}
	const chunk = 128
	for start := 0; start < len(units); start += chunk {
		end := start + chunk
		if end > len(units) {
			end = len(units)
		}
		inputs := make([]winInput, 0, (end-start)*2)
		for _, unit := range units[start:end] {
			inputs = append(inputs, newKeyInput(0, unit, winKeyEventUnicode))
			inputs = append(inputs, newKeyInput(0, unit, winKeyEventUnicode|winKeyEventKeyUp))
		}
		if err := sendWinInputs(inputs); err != nil {
			return err
		}
	}
	return nil
}

func currentVirtualScreen() virtualScreen {
	ensureDPIAware()
	return virtualScreen{
		X:      sysMetric(smXVirtualScreen),
		Y:      sysMetric(smYVirtualScreen),
		Width:  sysMetric(smCXVirtualScreen),
		Height: sysMetric(smCYVirtualScreen),
	}
}

// ---- Low-level human input hooks ----

type humanHookSink struct {
	notify func()
}

type hookInstall struct {
	tid  uint32
	done chan struct{}
}

type hookWatcher struct {
	cancel context.CancelFunc
	done   chan struct{}
}

type msllHookStruct struct {
	Pt        winPoint
	MouseData uint32
	Flags     uint32
	Time      uint32
	_         uint32
	ExtraInfo uintptr
}

type kbdllHookStruct struct {
	VkCode    uint32
	ScanCode  uint32
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

type winMSG struct {
	Hwnd    uintptr
	Message uint32
	_       uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      winPoint
	_       uint32
}

var (
	activeHumanHookSink atomic.Pointer[humanHookSink]
	watchStartMu        sync.Mutex
	humanHookMu         sync.Mutex
	currentHookWatcher  *hookWatcher
)

func lowLevelMouseHookProc(nCode uintptr, wParam uintptr, lParam uintptr) uintptr {
	if int32(nCode) >= 0 && lParam != 0 {
		info := (*msllHookStruct)(pointerFromUintptr(lParam))
		if info.Flags&(llmhfInjected|llmhfLowerILInject) == 0 && info.ExtraInfo != winInputExtraInfo {
			if sink := activeHumanHookSink.Load(); sink != nil && sink.notify != nil {
				sink.notify()
			}
		}
	}
	r, _, _ := procCallNextHookEx.Call(0, nCode, wParam, lParam)
	return r
}

func lowLevelKeyboardHookProc(nCode uintptr, wParam uintptr, lParam uintptr) uintptr {
	if int32(nCode) >= 0 && lParam != 0 {
		info := (*kbdllHookStruct)(pointerFromUintptr(lParam))
		if info.Flags&(llkhfInjected|llkhfLowerILInject) == 0 && info.ExtraInfo != winInputExtraInfo {
			if sink := activeHumanHookSink.Load(); sink != nil && sink.notify != nil {
				sink.notify()
			}
		}
	}
	r, _, _ := procCallNextHookEx.Call(0, nCode, wParam, lParam)
	return r
}

func installLowLevelHooks() (*hookInstall, error) {
	ready := make(chan error, 1)
	done := make(chan struct{})
	var tid uint32
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(done)
		mouseHook, _, _ := procSetWindowsHookExW.Call(whMouseLL, lowLevelMouseHookCallback, 0, 0)
		if mouseHook == 0 {
			ready <- errors.New("low-level mouse hook installation failed")
			return
		}
		keyboardHook, _, _ := procSetWindowsHookExW.Call(whKeyboardLL, lowLevelKeyboardHookCallback, 0, 0)
		if keyboardHook == 0 {
			procUnhookWindowsHookEx.Call(mouseHook)
			ready <- errors.New("low-level keyboard hook installation failed")
			return
		}
		tid = windows.GetCurrentThreadId()
		var msg winMSG
		procPeekMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0, pmNoRemove)
		ready <- nil
		for {
			r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
			if int32(r) <= 0 {
				break
			}
		}
		procUnhookWindowsHookEx.Call(keyboardHook)
		procUnhookWindowsHookEx.Call(mouseHook)
	}()
	if err := <-ready; err != nil {
		<-done
		return nil, err
	}
	return &hookInstall{tid: tid, done: done}, nil
}

func uninstallLowLevelHooks(install *hookInstall) {
	if install == nil {
		return
	}
	procPostThreadMessageW.Call(uintptr(install.tid), wmQuit, 0, 0)
	<-install.done
}

func (p *windowsPlatform) WatchHumanInput(ctx context.Context, onHuman func()) error {
	ctx = nonNilContext(ctx)
	if onHuman == nil {
		return fmt.Errorf("%w: human input callback is required", errUnavailable)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w: %v", errUnavailable, err)
	}
	watchStartMu.Lock()
	defer watchStartMu.Unlock()

	humanHookMu.Lock()
	old := currentHookWatcher
	currentHookWatcher = nil
	humanHookMu.Unlock()
	if old != nil {
		old.cancel()
		<-old.done
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w: %v", errUnavailable, err)
	}

	watchCtx, cancel := context.WithCancel(ctx)
	notifyCh := make(chan struct{}, 1)
	sink := &humanHookSink{notify: func() {
		select {
		case notifyCh <- struct{}{}:
		default:
		}
	}}
	dispatcherDone := make(chan struct{})
	go func() {
		defer close(dispatcherDone)
		for {
			select {
			case <-watchCtx.Done():
				return
			case <-notifyCh:
				onHuman()
			}
		}
	}()
	activeHumanHookSink.Store(sink)
	install, err := installLowLevelHooks()
	if err != nil {
		activeHumanHookSink.CompareAndSwap(sink, nil)
		cancel()
		<-dispatcherDone
		return fmt.Errorf("%w: %v", errUnavailable, err)
	}
	if err := ctx.Err(); err != nil {
		activeHumanHookSink.CompareAndSwap(sink, nil)
		cancel()
		uninstallLowLevelHooks(install)
		<-dispatcherDone
		return fmt.Errorf("%w: %v", errUnavailable, err)
	}
	watcher := &hookWatcher{cancel: cancel, done: make(chan struct{})}
	humanHookMu.Lock()
	currentHookWatcher = watcher
	humanHookMu.Unlock()
	go func() {
		defer close(watcher.done)
		<-watchCtx.Done()
		uninstallLowLevelHooks(install)
		activeHumanHookSink.CompareAndSwap(sink, nil)
		<-dispatcherDone
		humanHookMu.Lock()
		if currentHookWatcher == watcher {
			currentHookWatcher = nil
		}
		humanHookMu.Unlock()
	}()
	return nil
}
