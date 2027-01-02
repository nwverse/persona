package wincontrol

// protected.go is the fail-closed Windows protection predicate: sensitive authentication processes, secure desktop
// and lock surfaces, credential prompts, password managers and anything protectedapps already treats as never-operable.
// It also classifies a screen snapshot so the helper refuses writes while a protected window is on screen.

import (
	"strings"

	"github.com/nwverse/persona/server/internal/protectedapps"
	"github.com/nwverse/persona/server/internal/proto"
)

// lockState is the session screen-lock probe result. Known false means the state could not be verified and the
// server must fail closed. Reason, when set, is a short non-secret explanation safe to return.
type lockState struct {
	Locked bool
	Known  bool
	Reason string
}

// screenSnapshot is the running apps and windows used by protected-screen checks.
type screenSnapshot struct {
	Apps    []proto.PersonaControlScreenApp
	Windows []proto.PersonaControlScreenWindow
}

// windowsProtectedProcessTokens match process image paths and application names that must never receive synthetic
// input on Windows.
var windowsProtectedProcessTokens = []string{
	"consent.exe",
	"credentialuibroker.exe",
	"logonui.exe",
	"lockapp.exe",
	"smartscreen.exe",
	"lsass.exe",
	"winlogon.exe",
	"securityhealthsystray",
	"securityhealthservice",
	"securityhealthui",
	"1password",
	"keepass",
	"bitwarden",
	"dashlane",
	"lastpass",
	"enpass",
	"protonpass",
	"proton pass",
	"systemsettings",
	"system settings",
	"windows security",
	"credential manager",
	"user account control",
	"bitlocker",
}

// windowsProtectedTitleTokens match window titles of authentication prompts, secure surfaces and password managers.
var windowsProtectedTitleTokens = []string{
	"windows security",
	"credential manager",
	"user account control",
	"bitlocker",
	"windows defender",
	"windows hello",
	"sign-in options",
	"authentication required",
	"1password",
	"keepass",
	"bitwarden",
	"dashlane",
	"lastpass",
	"enpass",
	"proton pass",
	"protonpass",
	"system settings",
}

// windowsProtectedClassTokens match window classes of credential and secure-desktop surfaces.
var windowsProtectedClassTokens = []string{
	"credential dialog xaml host",
	"credentialdialog",
	"logonui",
	"lockapp",
	"shell_securescreen",
	"security dialog",
}

func normalizeProtectedText(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(s)), " "))
}

// windowsBaseName returns the final path component for both Windows and POSIX separators so tests can exercise
// Windows process paths on every host.
func windowsBaseName(path string) string {
	path = strings.TrimSpace(path)
	if i := strings.LastIndexAny(path, `\/`); i >= 0 {
		return path[i+1:]
	}
	return path
}

// isProtectedWindowsApp reports whether an app name or process image path identifies a protected or sensitive
// Windows application. It reuses protectedapps first so spoofing-resistant matching keeps working, then matches
// Windows process and credential tokens against the raw name, full path and base name.
func isProtectedWindowsApp(name, imagePath string) bool {
	name = strings.TrimSpace(name)
	imagePath = strings.TrimSpace(imagePath)
	if name == "" && imagePath == "" {
		return false
	}
	base := windowsBaseName(imagePath)
	if protectedapps.Is(imagePath, name) || protectedapps.IsProtectedOrVaultApp(imagePath, name) {
		return true
	}
	if base != "" && (protectedapps.Is("", base) || protectedapps.IsProtectedOrVaultApp("", base)) {
		return true
	}
	for _, value := range []string{name, imagePath, base} {
		lower := normalizeProtectedText(value)
		if lower == "" {
			continue
		}
		for _, token := range windowsProtectedProcessTokens {
			if strings.Contains(lower, token) {
				return true
			}
		}
	}
	return false
}

// isProtectedWindowsWindow reports whether an on-screen window's app, process image path, title or class belongs to
// a protected surface.
func isProtectedWindowsWindow(appName, imagePath, title, class string) bool {
	if isProtectedWindowsApp(appName, imagePath) {
		return true
	}
	title = strings.TrimSpace(title)
	if title != "" {
		if protectedapps.Is("", title) || protectedapps.IsProtectedOrVaultApp("", title) {
			return true
		}
		lower := normalizeProtectedText(title)
		for _, token := range windowsProtectedTitleTokens {
			if strings.Contains(lower, token) {
				return true
			}
		}
	}
	class = strings.TrimSpace(class)
	if class != "" {
		lower := normalizeProtectedText(class)
		for _, token := range windowsProtectedClassTokens {
			if strings.Contains(lower, token) {
				return true
			}
		}
	}
	return false
}

// targetProtected applies the static protected-app check to a control target before any lease or read.
func targetProtected(target target) bool {
	if isProtectedWindowsApp(target.App, target.App) {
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
		if isProtectedWindowsWindow(window.AppName, "", window.Title, window.AppName) {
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
		if isProtectedWindowsApp(app.Name, app.Bundle) {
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
