package devicecontrol

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

func normalizeBrowserOS(goos string) string {
	return strings.ToLower(strings.TrimSpace(goos))
}

// BrowserDesktopAwayError explains why a macOS ego lite browser call is refused when nobody is logged in to the Mac's
// graphical desktop (login window), and gives the safe recovery steps without recommending automatic login.
func BrowserDesktopAwayError(machine string) string {
	return fmt.Sprintf(
		"cannot run the browser on %s: no one is logged in to this Mac's desktop (login window), so ego lite cannot start. Log in to the desktop at the Mac or through Screen Sharing, then try again.",
		machine,
	)
}

// browserDesktopBlocking returns the desktop state that blocks a browser call: "away" on macOS, and "locked" or
// "away" on Windows. Active, unknown, non-macOS/non-Windows and Linux CDP browsers return "".
func browserDesktopBlocking(goos string, b *proto.Browser, c *proto.Computer) string {
	goos = normalizeBrowserOS(goos)
	var state string
	switch goos {
	case "darwin":
		state = proto.MacBrowserDesktop(goos, b, c)
	case "windows":
		if b != nil && b.Backend != "cdp" {
			if b.Desktop != "" {
				state = b.Desktop
			} else if c != nil {
				state = c.Desktop
			}
		}
	default:
		return ""
	}
	if goos == "windows" {
		if state == "locked" || state == "away" {
			return state
		}
		return ""
	}
	if state == "away" {
		return state
	}
	return ""
}

// browserDesktopRefusalMessage builds the refusal for a blocked desktop state without macOS-only guidance on Windows.
func browserDesktopRefusalMessage(goos, machine, state string) string {
	if normalizeBrowserOS(goos) == "windows" {
		if state == "locked" {
			return fmt.Sprintf(
				"cannot run the browser on %s: this Windows desktop is locked, so ego lite cannot run. Unlock the desktop on that computer, then try again.",
				machine,
			)
		}
		return fmt.Sprintf(
			"cannot run the browser on %s: no one is logged in to this Windows desktop, so ego lite cannot run. Sign in to the desktop on that computer, then try again.",
			machine,
		)
	}
	return BrowserDesktopAwayError(machine)
}

// RefuseAwayBrowser returns a refusal message when an ego browser's desktop is blocked: "away" (login window or
// another user on console) on macOS, and "locked" or "away" on Windows. Before refusing from cached status, it
// re-probes via refreshBrowser (and refreshComputer when only Computer.Desktop reported the blocking state) so a user
// who just signed in or unlocked is not stuck behind a stale snapshot. Active, unreported (older node), non-macOS,
// non-Windows and Linux CDP browsers return "".
func RefuseAwayBrowser(
	ctx context.Context,
	goos, machine string,
	b *proto.Browser,
	c *proto.Computer,
	refreshBrowser func(context.Context) *proto.Browser,
	refreshComputer func(context.Context) *proto.Computer,
) string {
	goos = normalizeBrowserOS(goos)
	state := browserDesktopBlocking(goos, b, c)
	if state == "" {
		return ""
	}
	if b != nil && b.Desktop == state && refreshBrowser != nil {
		b = refreshBrowser(ctx)
		state = browserDesktopBlocking(goos, b, c)
	}
	if (b == nil || b.Desktop == "") && c != nil && (c.Desktop == "away" || (goos == "windows" && c.Desktop == state)) && refreshComputer != nil {
		c = refreshComputer(ctx)
		state = browserDesktopBlocking(goos, b, c)
	}
	if state == "" {
		return ""
	}
	return browserDesktopRefusalMessage(goos, machine, state)
}

// EnrichLinuxTakeover appends the hub VNC screen takeover path and hint when a Linux CDP browser result reports
// needs_login and desktop VNC is available.
func EnrichLinuxTakeover(machineID, machineName string, res *proto.ComputerResult) {
	if res == nil || len(res.Output) == 0 {
		return
	}
	var obj map[string]any
	dec := json.NewDecoder(bytes.NewReader(res.Output))
	dec.UseNumber()
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return
	}
	needsLogin, _ := obj["needs_login"].(bool)
	if !needsLogin {
		return
	}
	screenPath := "/screen/" + url.PathEscape(machineID)
	obj["takeover_screen"] = screenPath
	obj["takeover_hint"] = fmt.Sprintf(
		"Manual sign-in, 2FA, or CAPTCHA completion is required. Ask the user to open %s (Web) or the Desktop VNC screen for %s in the Persona app to complete login, then continue.",
		screenPath, machineName,
	)
	if raw, err := json.Marshal(obj); err == nil {
		res.Output = json.RawMessage(raw)
	}
}

const (
	// cdpBackend matches the manager's Linux loopback Chromium CDP browser backend name.
	cdpBackend = "cdp"

	// linuxCDPSecretFillRefusal keeps the established Linux CDP refusal unchanged.
	linuxCDPSecretFillRefusal = "browser_run: op:// secret fill is only supported on macOS ego lite; on Linux complete sign-in via the machine's VNC screen or synced browser cookies"

	// windowsSecretFillRefusal refuses op:// fills on Windows until sealed fill is verified there. It avoids
	// macOS-only and Linux-VNC-only recovery guidance.
	windowsSecretFillRefusal = "browser_run: op:// secret fill is not supported on Windows yet; complete sign-in in the browser on that computer, then run the script without secret references"
)

// SupportsOS reports whether the built-in ego browser plugin may probe a computer with goos. macOS and Linux are
// always supported; Windows only when the node advertises nodeproto.BrowserWindowsEgoV1. Older Windows nodes omit the
// capability and stay hidden and unprobed.
func SupportsOS(goos string, hasCapability func(string) bool) bool {
	switch normalizeBrowserOS(goos) {
	case "darwin", "linux":
		return true
	case "windows":
		return hasCapability != nil && hasCapability(nodeproto.BrowserWindowsEgoV1)
	default:
		return false
	}
}

// ClampStatus clamps node-reported browser status for non-Linux machines. It clears Backend and ScreenPath on every
// system. On Windows it also restricts Desktop to active, locked or away and replaces macOS-only notes with neutral
// messages; other systems (macOS) keep the rest of the node status unchanged.
func ClampStatus(goos string, b proto.Browser) proto.Browser {
	b.Backend, b.ScreenPath = "", ""
	if normalizeBrowserOS(goos) != "windows" {
		return b
	}
	b.Desktop = clampWindowsDesktop(b.Desktop)
	b.Note = windowsSafeNote(b)
	return b
}

// ProjectBrowserInMachineExtras reports whether Browser status may be projected into clients' machine list for a
// computer with goos. Clients currently render macOS ego lite status and setup copy only; Windows and unknown systems
// stay unprojected until Stage 5 adds Windows copy and install flow to every client.
func ProjectBrowserInMachineExtras(goos string) bool {
	switch normalizeBrowserOS(goos) {
	case "darwin", "linux":
		return true
	default:
		return false
	}
}

// SecretFillRefusal returns the refusal for an op:// browser_run when the browser backend or platform cannot fill
// secrets, or "" only for macOS without an active CDP backend. A Linux CDP browser keeps its established refusal;
// Windows is refused with Windows-only recovery guidance and other non-macOS platforms fail closed.
func SecretFillRefusal(goos string, b *proto.Browser) string {
	if b != nil && b.Backend == cdpBackend {
		return linuxCDPSecretFillRefusal
	}
	switch normalizeBrowserOS(goos) {
	case "darwin":
		return ""
	case "windows":
		return windowsSecretFillRefusal
	default:
		return linuxCDPSecretFillRefusal
	}
}

func clampWindowsDesktop(state string) string {
	switch state {
	case "active", "locked", "away":
		return state
	default:
		return ""
	}
}

// windowsSafeNote keeps macOS-only node copy from ever reaching a Windows machine page or tool result.
func windowsSafeNote(b proto.Browser) string {
	if !hasMacOnlyBrowserCopy(b.Note) {
		return b.Note
	}
	switch {
	case !b.Installed:
		return i18n.T(i18n.En, "hub-browser.rpc_windows_missing")
	case !b.SetUp:
		return i18n.T(i18n.En, "hub-browser.rpc_setup")
	case b.Desktop == "locked":
		return i18n.T(i18n.En, "hub-browser.rpc_windows_desktop_locked")
	case b.Desktop == "away":
		return i18n.T(i18n.En, "hub-browser.rpc_windows_desktop_away")
	default:
		return i18n.T(i18n.En, "hub-browser.rpc_unknown")
	}
}

func hasMacOnlyBrowserCopy(note string) bool {
	if note == "" {
		return false
	}
	for _, marker := range []string{
		"macOS", "Touch ID", "biometrickitd", "ego lite.app", "/Applications", "Screen Sharing",
		// i18n-ignore: macOS zh-Hans copy tokens stripped for Windows sanitization
		"\u89e6\u63a7 ID", "\u5c4f\u5e55\u5171\u4eab", "\u8fd9\u53f0 Mac",
	} {
		if strings.Contains(note, marker) {
			return true
		}
	}
	for i := 0; i+3 <= len(note); i++ {
		if note[i:i+3] != "Mac" {
			continue
		}
		beforeLetter := i > 0 && isASCIILetter(note[i-1])
		afterLetter := i+3 < len(note) && isASCIILetter(note[i+3])
		if !beforeLetter && !afterLetter {
			return true
		}
	}
	return false
}

func isASCIILetter(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}
