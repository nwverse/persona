package extmgr

// Sign-ins in the assistant browser (ego lite on macOS, loopback CDP on Linux) and the sidebar remote browser
// profiles (remote_strict, remote_private_allowed) (#1304, docs/plans/plan-ego-browser.md "Importing cookies"):
// the machine page's "Browser sign-ins" lists the sites with cookies, imports cookies the user picked in a file on
// their phone or in the web app, and clears a site's or all. Cookies are credentials:
//   - only the user's own signed-in apps may do any of it (byOwnDevice): not the pairing token in hub.json the CLI and
//     the assistant's processes hold, not a watch, a machine or another hub; and no tool of the assistant's reaches it;
//   - the hub passes an import straight to the node and keeps nothing: not in the database, not on disk, not in a log
//     (the log says which machine, profile, how many and which sites), so the machine must be online;
//   - the node writes them through the script's stdin or the remote profile's pipe-backed CDP and gives back no value;
//   - the legacy assistant-browser routes never accept a profile, and a non-empty profile uses the distinct
//     /browser/profiles/{profile}/cookies route so an older Hub cannot silently run it against the assistant jar;
//   - a non-empty profile is sent only to a node advertising nodeproto.RemoteBrowserCookiesV1, and works without the
//     assistant browser extension being enabled.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/extmgr/cookiesync"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// maxCookieBody bounds an import's body: a whole browser's jar is well under it.
const maxCookieBody = 8 << 20

// browserCookies serves the legacy assistant-browser route: GET (list), POST (import {"cookies": [...]}) and
// DELETE with ?site=a&site=b or ?all=1 (clear) on /api/v1/machines/{mid}/browser/cookies.
func (h *Manager) browserCookies(w http.ResponseWriter, r *http.Request, m *Machine) {
	if !byOwnDevice(r.Context()) {
		writeErr(w, http.StatusForbidden, i18n.Err("hub-browser_cookies.err_forbidden"))
		return
	}
	h.serveBrowserCookies(w, r, m, proto.BrowserCookieProfileAssistant, false)
}

// profileBrowserCookies serves the explicit rolling-upgrade-safe remote-profile route:
// GET/POST/DELETE /api/v1/machines/{mid}/browser/profiles/{profile}/cookies. An older Hub has no such route and
// answers 404 instead of silently ignoring the profile and touching the assistant browser jar.
func (h *Manager) profileBrowserCookies(w http.ResponseWriter, r *http.Request, m *Machine) {
	if !byOwnDevice(r.Context()) {
		writeErr(w, http.StatusForbidden, i18n.Err("hub-browser_cookies.err_forbidden"))
		return
	}
	profile, err := proto.ParseBrowserCookieProfile(r.PathValue("profile"))
	if err == nil && !profile.IsRemote() {
		err = errors.New("browser.cookies: profile must be a remote browser profile")
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	h.serveBrowserCookies(w, r, m, profile, true)
}

func (h *Manager) serveBrowserCookies(w http.ResponseWriter, r *http.Request, m *Machine, profile proto.BrowserCookieProfile, profileRoute bool) {
	var in struct {
		Profile proto.BrowserCookieProfile `json:"profile"`
		Cookies []proto.BrowserCookie      `json:"cookies"`
	}
	if r.Method == http.MethodPost {
		if err := decodeJSONBody(w, r, &in, maxCookieBody); err != nil {
			writeBodyErr(w, err, i18n.Err("hub-browser_cookies.err_bad_cookies"))
			return
		}
	}
	q := proto.BrowserCookieProfile(r.URL.Query().Get("profile"))
	if !profileRoute {
		if q != proto.BrowserCookieProfileAssistant || in.Profile != proto.BrowserCookieProfileAssistant {
			writeErr(w, http.StatusBadRequest, errors.New("browser.cookies: profile requires the profiles route"))
			return
		}
	} else if (q != proto.BrowserCookieProfileAssistant && q != profile) || (in.Profile != proto.BrowserCookieProfileAssistant && in.Profile != profile) {
		writeErr(w, http.StatusBadRequest, errors.New("profile in query or body differs from the path"))
		return
	}
	switch profile {
	case proto.BrowserCookieProfileAssistant:
		if h.browserOf(m) == nil {
			writeErr(w, http.StatusNotFound, i18n.Err("hub-browser_cookies.err_off"))
			return
		}
	case proto.BrowserCookieProfileRemoteStrict, proto.BrowserCookieProfileRemotePrivateAllowed:
		if err := cookiesync.CheckCapability(profile, m.hasCapability(nodeproto.RemoteBrowserCookiesV1)); err != nil {
			writeErr(w, http.StatusConflict, i18n.Err("hub-browser_cookies.err_remote_unsupported"))
			return
		}
	default:
		writeErr(w, http.StatusBadRequest, errors.New("browser.cookies: unknown profile"))
		return
	}
	if !m.isOnline() {
		writeErr(w, http.StatusConflict, i18n.Err("hub-browser_cookies.err_offline"))
		return
	}
	method, params := "browser.cookies.list", map[string]any{}
	cookiesync.AddProfileParam(params, profile)
	what := ""
	switch r.Method {
	case http.MethodPost:
		if len(in.Cookies) == 0 {
			writeErr(w, http.StatusBadRequest, i18n.Err("hub-browser_cookies.err_no_cookies"))
			return
		}
		method, params["cookies"] = "browser.cookies.import", in.Cookies
		what = fmt.Sprintf("import %d for %s", len(in.Cookies), cookiesync.CookieSites(in.Cookies))
	case http.MethodDelete:
		q := r.URL.Query()
		all := q.Get("all") == "1"
		sites := q["site"]
		if !all && len(sites) == 0 {
			writeErr(w, http.StatusBadRequest, i18n.Err("hub-browser_cookies.err_which_sites"))
			return
		}
		method, params["sites"], params["all"] = "browser.cookies.clear", sites, all
		what = "clear " + strings.Join(sites, ",")
		if all {
			what = "clear all"
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute+15*time.Second)
	defer cancel()
	var out proto.BrowserCookies
	if err := m.callBuiltin(ctx, method, params, &out); err != nil {
		writeErr(w, http.StatusConflict, cookiesync.CallError(err))
		return
	}
	if out.Profile == proto.BrowserCookieProfileAssistant {
		out.Profile = profile
	}
	if what != "" { // an audit line: who did what where, never a value
		h.logf("[%s] browser cookies %s by %s%s: imported %d, skipped %d, removed %d", m.cfg.ID, what,
			principalOf(r.Context()).Name, cookiesync.ProfileNote(profile), out.Imported, out.Skipped, out.Removed)
	}
	if out.Sites == nil {
		out.Sites = []proto.BrowserCookieSite{}
	}
	writeJSON(w, out)
}

func (m *Machine) hasCapability(capability string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Contains(m.info.Capabilities, capability)
}
