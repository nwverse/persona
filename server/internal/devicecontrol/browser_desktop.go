package devicecontrol

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"

	"github.com/nwverse/persona/server/internal/proto"
)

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
	if goos == "windows" {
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
