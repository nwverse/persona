package linuxcontrol

// protected.go is the fail-closed Linux protection predicate: sensitive authentication agents, pinentry, keyrings,
// password managers, desktop settings and anything protectedapps already treats as never-operable. It also classifies
// a screen snapshot so the helper refuses writes while a protected window is on screen.

import (
	"strings"

	"github.com/nwverse/persona/server/internal/protectedapps"
	"github.com/nwverse/persona/server/internal/proto"
)

// lockState is the session screen-lock probe result. Known false means the state could not be verified and the
// server must fail closed.
type lockState struct {
	Locked bool
	Known  bool
}

// screenSnapshot is the running apps and windows used by protected-screen checks.
type screenSnapshot struct {
	Apps    []proto.PersonaControlScreenApp
	Windows []proto.PersonaControlScreenWindow
}

// linuxProtectedTokens match process, application or class names that must never receive synthetic input on Linux.
var linuxProtectedTokens = []string{
	"polkit",
	"pinentry",
	"gnome-keyring",
	"seahorse",
	"kwallet",
	"ssh-askpass",
	"ksshaskpass",
	"askpass",
	"1password",
	"bitwarden",
	"keepassxc",
	"keepass",
	"lastpass",
	"dashlane",
	"enpass",
	"keychain",
	"keyring",
	"passwords",
	"system settings",
	"systemsettings",
	"gnome-control-center",
	"gnome-settings",
	"gnome.settings",
	"unity-control-center",
	"mate-control-center",
	"xfce4-settings-manager",
	"lxqt-config",
	"authentication-agent",
}

// linuxProtectedTitleTokens match window titles of authentication prompts and keyring unlock dialogs.
var linuxProtectedTitleTokens = []string{
	"authentication required",
	"authentication request",
	"authentication agent",
	"polkit",
	"pinentry",
	"unlock keyring",
	"keyring",
	"kwallet",
	"ssh-askpass",
	"askpass",
	"1password",
	"bitwarden",
	"keepass",
	"system settings",
	"systemsettings",
	"gnome control center",
	"gnome settings",
}

func normalizeProtectedText(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(s)), " "))
}

// isProtectedLinuxApp reports whether an app name or bundle id identifies a protected or sensitive Linux application.
// It reuses protectedapps first so spoofing-resistant matching and macOS names keep working, then matches Linux
// desktop tokens.
func isProtectedLinuxApp(name, bundle string) bool {
	name = strings.TrimSpace(name)
	bundle = strings.TrimSpace(bundle)
	if name == "" && bundle == "" {
		return false
	}
	if protectedapps.Is(bundle, name) || protectedapps.IsProtectedOrVaultApp(bundle, name) {
		return true
	}
	for _, value := range []string{name, bundle} {
		lower := normalizeProtectedText(value)
		if lower == "" {
			continue
		}
		for _, token := range linuxProtectedTokens {
			if strings.Contains(lower, token) {
				return true
			}
		}
	}
	return false
}

// isProtectedLinuxWindow reports whether an on-screen window's app or title belongs to a protected surface.
func isProtectedLinuxWindow(appName, title string) bool {
	if isProtectedLinuxApp(appName, "") {
		return true
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return false
	}
	if protectedapps.Is("", title) || protectedapps.IsProtectedOrVaultApp("", title) {
		return true
	}
	lower := normalizeProtectedText(title)
	for _, token := range linuxProtectedTitleTokens {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

// targetProtected applies the static protected-app check to a control target before any lease or read.
func targetProtected(target target) bool {
	if isProtectedLinuxApp(target.App, "") {
		return true
	}
	return false
}

// screenProtected reports whether any on-screen window or active application is protected, with a short non-secret
// reason naming the surface.
func screenProtected(snapshot screenSnapshot) (bool, string) {
	for _, window := range snapshot.Windows {
		if !window.OnScreen {
			continue
		}
		if isProtectedLinuxWindow(window.AppName, window.Title) {
			name := strings.TrimSpace(window.AppName)
			if name == "" {
				name = strings.TrimSpace(window.Title)
			}
			if name == "" {
				name = "protected window"
			}
			return true, "protected window is on screen: " + name
		}
	}
	for _, app := range snapshot.Apps {
		if !app.Active {
			continue
		}
		if isProtectedLinuxApp(app.Name, app.Bundle) {
			name := strings.TrimSpace(app.Name)
			if name == "" {
				name = strings.TrimSpace(app.Bundle)
			}
			if name == "" {
				name = "protected application"
			}
			return true, "protected app is active: " + name
		}
	}
	return false, ""
}
