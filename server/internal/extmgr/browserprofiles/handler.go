// Package browserprofiles holds the manager-side browser cookie and storage-state routes for the assistant browser
// and the sidebar remote browser profiles. The routes are strictly owner-app-only, validate remote profile
// names and capability gates, forward value-free requests to the node's built-in browser methods, and log only
// machine ids, profiles, sites and counts.
//
//persona:layer application
package browserprofiles

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/extmgr/cookiesync"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// maxCookieBody bounds an import's body: a whole browser's jar is well under it.
const maxCookieBody = 8 << 20

// Target is the machine a browser profile route acts on.
type Target interface {
	ID() string
	HasCapability(capability string) bool
	IsOnline() bool
	CallBuiltin(ctx context.Context, method string, params, out any) error
}

func writeJSON(w http.ResponseWriter, v any) { apierr.WriteJSON(w, v) }

func writeErr(w http.ResponseWriter, status int, err error) { apierr.Write(w, status, err) }

func writeErrCode(w http.ResponseWriter, status int, code string, err error) {
	apierr.WriteCode(w, status, code, err)
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, v any, limit int64) error {
	return json.NewDecoder(http.MaxBytesReader(w, r.Body, limit)).Decode(v)
}

func writeBodyErr(w http.ResponseWriter, err, bad error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeErrCode(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge,
			fmt.Errorf("request body is larger than %d bytes", tooLarge.Limit))
		return
	}
	writeErr(w, http.StatusBadRequest, bad)
}

// ServeCookies serves the legacy assistant-browser route: GET (list), POST (import {"cookies": [...]}) and DELETE
// with ?site=a&site=b or ?all=1 (clear) on /api/v1/machines/{mid}/browser/cookies.
func ServeCookies(w http.ResponseWriter, r *http.Request, t Target, ownDevice bool, actor string, browserAvailable func() bool, logf func(string, ...any)) {
	if !ownDevice {
		writeErr(w, http.StatusForbidden, i18n.Err("hub-browser_cookies.err_forbidden"))
		return
	}
	serveBrowserCookies(w, r, t, proto.BrowserCookieProfileAssistant, false, actor, browserAvailable, logf)
}

// ServeProfileCookies serves the explicit rolling-upgrade-safe remote-profile route:
// GET/POST/DELETE /api/v1/machines/{mid}/browser/profiles/{profile}/cookies. An older Hub has no such route and
// answers 404 instead of silently ignoring the profile and touching the assistant browser jar.
func ServeProfileCookies(w http.ResponseWriter, r *http.Request, t Target, ownDevice bool, actor string, browserAvailable func() bool, logf func(string, ...any)) {
	if !ownDevice {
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
	serveBrowserCookies(w, r, t, profile, true, actor, browserAvailable, logf)
}

func serveBrowserCookies(w http.ResponseWriter, r *http.Request, t Target, profile proto.BrowserCookieProfile, profileRoute bool, actor string, browserAvailable func() bool, logf func(string, ...any)) {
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
	includeStorage := false
	switch r.URL.Query().Get("include_storage") {
	case "", "0":
	case "1":
		includeStorage = true
	default:
		writeErr(w, http.StatusBadRequest, errors.New("include_storage must be 1 or omitted"))
		return
	}
	if includeStorage {
		if !profileRoute {
			writeErr(w, http.StatusBadRequest, errors.New("include_storage requires the profiles route"))
			return
		}
		if r.Method != http.MethodDelete {
			writeErr(w, http.StatusBadRequest, errors.New("include_storage is only valid when clearing"))
			return
		}
	}
	switch profile {
	case proto.BrowserCookieProfileAssistant:
		if browserAvailable == nil || !browserAvailable() {
			writeErr(w, http.StatusNotFound, i18n.Err("hub-browser_cookies.err_off"))
			return
		}
	case proto.BrowserCookieProfileRemoteStrict, proto.BrowserCookieProfileRemotePrivateAllowed:
		if err := cookiesync.CheckCapability(profile, t.HasCapability(nodeproto.RemoteBrowserCookiesV1)); err != nil {
			writeErr(w, http.StatusConflict, i18n.Err("hub-browser_cookies.err_remote_unsupported"))
			return
		}
		if includeStorage && cookiesync.CheckStorageStateCapability(t.HasCapability(nodeproto.RemoteBrowserStorageStateV1)) != nil {
			writeErr(w, http.StatusConflict, i18n.Err("hub-browser_cookies.err_remote_storage_unsupported"))
			return
		}
	default:
		writeErr(w, http.StatusBadRequest, errors.New("browser.cookies: unknown profile"))
		return
	}
	if !t.IsOnline() {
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
		if includeStorage {
			params["include_storage"] = true
		}
		what = "clear " + strings.Join(sites, ",")
		if all {
			what = "clear all"
		}
		if includeStorage {
			what += " with storage"
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute+15*time.Second)
	defer cancel()
	var out proto.BrowserCookies
	if err := t.CallBuiltin(ctx, method, params, &out); err != nil {
		writeErr(w, http.StatusConflict, cookiesync.CallError(err))
		return
	}
	if out.Profile == proto.BrowserCookieProfileAssistant {
		out.Profile = profile
	}
	if what != "" { // an audit line: who did what where, never a value
		if logf != nil {
			if includeStorage {
				logf("[%s] browser cookies %s by %s%s: imported %d, skipped %d, removed %d, cleared origins %d", t.ID(), what,
					actor, cookiesync.ProfileNote(profile), out.Imported, out.Skipped, out.Removed, out.ClearedOrigins)
			} else {
				logf("[%s] browser cookies %s by %s%s: imported %d, skipped %d, removed %d", t.ID(), what,
					actor, cookiesync.ProfileNote(profile), out.Imported, out.Skipped, out.Removed)
			}
		}
	}
	if out.Sites == nil {
		out.Sites = []proto.BrowserCookieSite{}
	}
	writeJSON(w, out)
}

// ServeStorageState imports cookies and localStorage into a sidebar remote browser profile:
// POST /api/v1/machines/{mid}/browser/profiles/{profile}/storage-state. The route is rolling-upgrade safe (an older
// Hub has no such route and answers 404), strictly owner-app-only, remote-profile-only and gated on the node
// advertising remote_browser_storage_state_v1. The Hub validates the Playwright-compatible payload with
// internal/browsercookies, forwards it to the node's browser.storage_state.import method, keeps nothing on disk or
// in the database, and logs only the machine id, profile, site names and value-free counts.
func ServeStorageState(w http.ResponseWriter, r *http.Request, t Target, ownDevice bool, actor string, logf func(string, ...any)) {
	if !ownDevice {
		writeErr(w, http.StatusForbidden, i18n.Err("hub-browser_cookies.err_forbidden"))
		return
	}
	profile, err := proto.ParseBrowserCookieProfile(r.PathValue("profile"))
	if err == nil && !profile.IsRemote() {
		err = errors.New("browser.storage_state: profile must be a remote browser profile")
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if q := proto.BrowserCookieProfile(r.URL.Query().Get("profile")); q != proto.BrowserCookieProfileAssistant && q != profile {
		writeErr(w, http.StatusBadRequest, errors.New("profile in query differs from the path"))
		return
	}
	var in proto.BrowserStorageState
	if err := decodeJSONBody(w, r, &in, cookiesync.MaxStorageStateBody); err != nil {
		writeBodyErr(w, err, i18n.Err("hub-browser_cookies.err_bad_cookies"))
		return
	}
	if err := cookiesync.CheckStorageStateCapability(t.HasCapability(nodeproto.RemoteBrowserStorageStateV1)); err != nil {
		writeErr(w, http.StatusConflict, i18n.Err("hub-browser_cookies.err_remote_storage_unsupported"))
		return
	}
	if !t.IsOnline() {
		writeErr(w, http.StatusConflict, i18n.Err("hub-browser_cookies.err_offline"))
		return
	}
	validated, err := cookiesync.ValidateStorageState(in)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	params := map[string]any{"profile": string(profile), "sites": validated.Sites}
	if len(validated.Cookies) > 0 {
		params["cookies"] = validated.Cookies
	}
	if len(validated.Origins) > 0 {
		params["origins"] = validated.Origins
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute+15*time.Second)
	defer cancel()
	var out proto.BrowserStorageStateImportResult
	if err := t.CallBuiltin(ctx, "browser.storage_state.import", params, &out); err != nil {
		writeErr(w, http.StatusConflict, cookiesync.CallError(err))
		return
	}
	if out.Profile == proto.BrowserCookieProfileAssistant {
		out.Profile = profile
	}
	if out.Sites == nil {
		out.Sites = []proto.BrowserCookieSite{}
	}
	if logf != nil {
		logf("[%s] browser storage state import profile=%s: cookies %d, origins %d, keys %d, sites %s",
			t.ID(), profile, out.ImportedCookies, out.ImportedOrigins, out.ImportedStorageKeys, cookiesync.SitesNote(validated.Sites))
	}
	writeJSON(w, out)
}
