// Package browsergate holds the manager-side browser platform gate: which computer systems the built-in ego
// browser plugin may probe, how non-Linux node status is clamped before it reaches clients, and when op:// secret
// fill must be refused. It is pure so the extension manager and its tests share one policy implementation.
//
//persona:layer library
package browsergate

import (
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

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
	switch goos {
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
	if goos != "windows" {
		return b
	}
	b.Desktop = clampWindowsDesktop(b.Desktop)
	b.Note = windowsSafeNote(b)
	return b
}

// SecretFillRefusal returns the refusal for an op:// browser_run when the browser backend or platform cannot fill
// secrets, or "" when the existing secret-fill path is allowed. A Linux CDP browser keeps its established refusal;
// Windows is refused with Windows-only recovery guidance.
func SecretFillRefusal(b *proto.Browser, windows bool) string {
	if b != nil && b.Backend == cdpBackend {
		return linuxCDPSecretFillRefusal
	}
	if windows {
		return windowsSecretFillRefusal
	}
	return ""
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
