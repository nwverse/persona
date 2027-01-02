package nodecua

// resolveAppByPID and resolveAppByWindowID resolve pid-only or window-only persona_native targets to app display name
// and bundle identifier. Platform lookups are bounded and shell-free; every failure (non-positive id, dead process or
// missing window, lookup error, empty identity) returns empty strings so open_lease, tree, act and batch fail closed
// before reading or acting.

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// lookupRunningAppByPID and lookupRunningAppByWindowID are the platform-specific identity probes. Tests replace them
// or call resolveAppByPIDFrom / resolveAppByWindowIDFrom with their own lookup.
var (
	lookupRunningAppByPID      = platformLookupAppByPID
	lookupRunningAppByWindowID = platformLookupAppByWindowID
)

// defaultResolveAppByPID resolves pid through the installed platform lookup.
func defaultResolveAppByPID(pid int) (string, string) {
	return resolveAppByPIDFrom(pid, lookupRunningAppByPID)
}

// defaultResolveAppByWindowID resolves windowID through the installed platform lookup.
func defaultResolveAppByWindowID(windowID int) (string, string) {
	return resolveAppByWindowIDFrom(windowID, lookupRunningAppByWindowID)
}

// resolveTargetIdentity resolves any pid/window target to its real owner and validates that both ids and the
// supplied app agree. A non-empty reason means the caller must fail closed before any helper operation.
func (s *controlService) resolveTargetIdentity(app string, pid, windowID int) (string, string, string) {
	supplied := strings.TrimSpace(app)
	hasPID, hasWindow := pid != 0, windowID != 0
	if !hasPID && !hasWindow {
		return app, "", ""
	}
	var resolvedApp, resolvedBundle string
	if hasPID {
		if pid > 0 && s.resolveAppByPID != nil {
			resolvedApp, resolvedBundle = s.resolveAppByPID(pid)
		}
		resolvedApp, resolvedBundle = strings.TrimSpace(resolvedApp), strings.TrimSpace(resolvedBundle)
		if resolvedApp == "" {
			resolvedApp = resolvedBundle
		}
		if resolvedApp == "" {
			return "", "", "target pid could not be resolved to a running app"
		}
	}
	if hasWindow {
		winApp, winBundle := "", ""
		if windowID > 0 && s.resolveAppByWindowID != nil {
			winApp, winBundle = s.resolveAppByWindowID(windowID)
		}
		winApp, winBundle = strings.TrimSpace(winApp), strings.TrimSpace(winBundle)
		if winApp == "" {
			winApp = winBundle
		}
		if winApp == "" {
			return "", "", "target window could not be resolved to a running app"
		}
		if hasPID && !sameResolvedTarget(resolvedApp, resolvedBundle, winApp, winBundle) {
			return "", "", "target pid and window_id do not resolve to the same app"
		}
		if !hasPID {
			resolvedApp, resolvedBundle = winApp, winBundle
		} else if resolvedBundle == "" {
			resolvedBundle = winBundle
		}
	}
	if supplied != "" && !appMatchesResolved(supplied, resolvedApp, resolvedBundle) {
		return "", "", fmt.Sprintf("target app %q does not match resolved app %q", supplied, resolvedApp)
	}
	return resolvedApp, resolvedBundle, ""
}

func normalizeIdentity(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

func appMatchesResolved(app, resolvedApp, resolvedBundle string) bool {
	a := normalizeIdentity(app)
	if a == "" {
		return true
	}
	return a == normalizeIdentity(resolvedApp) || normalizeIdentity(resolvedBundle) != "" && a == normalizeIdentity(resolvedBundle)
}

func sameResolvedTarget(aApp, aBundle, bApp, bBundle string) bool {
	aa, ab := normalizeIdentity(aApp), normalizeIdentity(aBundle)
	ba, bb := normalizeIdentity(bApp), normalizeIdentity(bBundle)
	if ab != "" && bb != "" {
		if ab != bb {
			return false
		}
		return aa == "" || ba == "" || aa == ba || aa == ab || ba == bb
	}
	if aa != "" && (aa == ba || aa == bb) {
		return true
	}
	return ba != "" && (ba == aa || ba == ab)
}

// targetProtected checks both the resolved display name and bundle identifier against the protected predicate.
func (s *controlService) targetProtected(app, bundle string, pid, windowID int) bool {
	if s.protectedTarget(app, pid, windowID) {
		return true
	}
	return bundle != "" && bundle != app && s.protectedTarget(bundle, pid, windowID)
}

// targetProtectedAll checks the caller-supplied app plus the resolved display name and bundle identifier.
func (s *controlService) targetProtectedAll(supplied, app, bundle string, pid, windowID int) bool {
	if supplied = strings.TrimSpace(supplied); supplied != "" && s.protectedTarget(supplied, pid, windowID) {
		return true
	}
	return s.targetProtected(app, bundle, pid, windowID)
}

// resolveAppByPIDFrom rejects non-positive pids without touching lookup and returns trimmed names only when pid
// resolves to a running app with a non-empty name or bundle identifier.
func resolveAppByPIDFrom(pid int, lookup func(int) (app, bundle string, ok bool)) (string, string) {
	return resolveIdentityFrom(pid, lookup)
}

// resolveAppByWindowIDFrom rejects non-positive window ids without touching lookup and returns trimmed names only
// when windowID resolves to a running app with a non-empty name or bundle identifier.
func resolveAppByWindowIDFrom(windowID int, lookup func(int) (app, bundle string, ok bool)) (string, string) {
	return resolveIdentityFrom(windowID, lookup)
}

func resolveIdentityFrom(id int, lookup func(int) (app, bundle string, ok bool)) (string, string) {
	if id <= 0 || lookup == nil {
		return "", ""
	}
	app, bundle, ok := lookup(id)
	if !ok {
		return "", ""
	}
	app, bundle = strings.TrimSpace(app), strings.TrimSpace(bundle)
	if app == "" {
		app = bundle
	}
	if app == "" {
		return "", ""
	}
	return app, bundle
}

const nativeIdentityLookupTimeout = 2 * time.Second

const pidLookupScript = `ObjC.import('AppKit');
function run(a) {
  const pid = Number(a[0]);
  if (!Number.isInteger(pid) || pid <= 0) return '';
  const app = $.NSRunningApplication.runningApplicationWithProcessIdentifier(pid);
  if (app.isNil() || app.isTerminated) return '';
  const name = ObjC.unwrap(app.localizedName) || '';
  const bundle = ObjC.unwrap(app.bundleIdentifier) || '';
  return JSON.stringify({name: String(name), bundle: String(bundle)});
}`

const windowLookupScript = `ObjC.import('CoreGraphics');
ObjC.import('AppKit');
function run(a) {
  const windowID = Number(a[0]);
  if (!Number.isInteger(windowID) || windowID <= 0) return '';
  const raw = $.CGWindowListCopyWindowInfo($.kCGWindowListOptionIncludingWindow, windowID);
  if (!raw) return '';
  const windows = ObjC.deepUnwrap(ObjC.castRefToObject(raw));
  if (!Array.isArray(windows)) return '';
  var ownerPID = 0;
  for (var i = 0; i < windows.length; i++) {
    if (Number(windows[i].kCGWindowNumber) === windowID) {
      ownerPID = Number(windows[i].kCGWindowOwnerPID);
      break;
    }
  }
  if (!ownerPID) return '';
  const app = $.NSRunningApplication.runningApplicationWithProcessIdentifier(ownerPID);
  if (app.isNil() || app.isTerminated) return '';
  const name = ObjC.unwrap(app.localizedName) || '';
  const bundle = ObjC.unwrap(app.bundleIdentifier) || '';
  return JSON.stringify({name: String(name), bundle: String(bundle)});
}`

// platformLookupAppByPID asks AppKit's NSRunningApplication for pid's localized name and bundle identifier through
// JXA (osascript -l JavaScript) on macOS. The script is fixed and the pid travels as one argv argument, so no shell
// is involved and no input is interpolated into code. The call is bounded by a short timeout and never takes a node
// lock. Non-darwin builds and invalid, terminated or unknown pids fail closed.
func platformLookupAppByPID(pid int) (string, string, bool) {
	return platformLookupAppIdentity(pid, pidLookupScript)
}

// platformLookupAppByWindowID resolves windowID to its owner process and app identity through a fixed JXA script on
// macOS using CoreGraphics window metadata and AppKit's NSRunningApplication. The fixed script receives only the
// numeric window id as one argv argument, is bounded by a short timeout and never takes a node lock. Non-darwin
// builds and invalid, missing or terminated windows fail closed.
func platformLookupAppByWindowID(windowID int) (string, string, bool) {
	return platformLookupAppIdentity(windowID, windowLookupScript)
}

func platformLookupAppIdentity(id int, script string) (string, string, bool) {
	if id <= 0 || runtime.GOOS != "darwin" {
		return "", "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), nativeIdentityLookupTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/bin/osascript", "-l", "JavaScript", "-e", script, strconv.Itoa(id)).Output()
	if err != nil {
		return "", "", false
	}
	trimmed := strings.TrimSpace(string(out))
	if trimmed == "" || trimmed == "null" {
		return "", "", false
	}
	var v struct {
		Name   string `json:"name"`
		Bundle string `json:"bundle"`
	}
	if json.Unmarshal([]byte(trimmed), &v) != nil {
		return "", "", false
	}
	name, bundle := strings.TrimSpace(v.Name), strings.TrimSpace(v.Bundle)
	if name == "" && bundle == "" {
		return "", "", false
	}
	return name, bundle, true
}
