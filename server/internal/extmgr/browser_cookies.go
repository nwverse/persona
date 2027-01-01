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
//   - a non-empty profile is sent only to a node advertising nodeproto.RemoteBrowserCookiesV1, and works without the
//     assistant browser extension being enabled.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/extmgr/cookiesync"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// maxCookieBody bounds an import's body: a whole browser's jar is well under it.
const maxCookieBody = 8 << 20

// browserCookies: GET (list) and POST (import {"cookies": [...], "profile": ...}) /api/v1/machines/{mid}/browser/cookies,
// DELETE with ?site=a&site=b or ?all=1 (clear); every method accepts ?profile= for a sidebar remote browser profile.
func (h *Manager) browserCookies(w http.ResponseWriter, r *http.Request, m *Machine) {
	if !byOwnDevice(r.Context()) {
		writeErr(w, http.StatusForbidden, i18n.Err("hub-browser_cookies.err_forbidden"))
		return
	}
	var in struct {
		Profile string                `json:"profile"`
		Cookies []proto.BrowserCookie `json:"cookies"`
	}
	if r.Method == http.MethodPost {
		if err := decodeJSONBody(w, r, &in, maxCookieBody); err != nil {
			writeBodyErr(w, err, i18n.Err("hub-browser_cookies.err_bad_cookies"))
			return
		}
	}
	profile, err := browserCookieProfile(r, in.Profile)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if profile == "" {
		if h.browserOf(m) == nil {
			writeErr(w, http.StatusNotFound, i18n.Err("hub-browser_cookies.err_off"))
			return
		}
	} else if err := cookiesync.CheckCapability(profile, m.hasCapability(nodeproto.RemoteBrowserCookiesV1)); err != nil {
		writeErr(w, http.StatusConflict, i18n.Err("hub-browser_cookies.err_remote_unsupported"))
		return
	}
	if !m.isOnline() {
		writeErr(w, http.StatusConflict, i18n.Err("hub-browser_cookies.err_offline"))
		return
	}
	method, params := "browser.cookies.list", map[string]any{}
	addCookieProfile(params, profile)
	what := ""
	switch r.Method {
	case http.MethodPost:
		if len(in.Cookies) == 0 {
			writeErr(w, http.StatusBadRequest, i18n.Err("hub-browser_cookies.err_no_cookies"))
			return
		}
		method, params["cookies"] = "browser.cookies.import", in.Cookies
		what = fmt.Sprintf("import %d for %s", len(in.Cookies), cookieSites(in.Cookies))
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
		writeErr(w, http.StatusConflict, cookieSyncCallErr(err))
		return
	}
	if out.Profile == "" {
		out.Profile = profile
	}
	if what != "" { // an audit line: who did what where, never a value
		h.logf("[%s] browser cookies %s by %s%s: imported %d, skipped %d, removed %d", m.cfg.ID, what,
			principalOf(r.Context()).Name, cookieProfileNote(profile), out.Imported, out.Skipped, out.Removed)
	}
	if out.Sites == nil {
		out.Sites = []proto.BrowserCookieSite{}
	}
	writeJSON(w, out)
}

// browserCookieProfile resolves the optional profile from the query (all methods) and the POST body, refusing a
// mismatch or any unknown value fail-closed.
func browserCookieProfile(r *http.Request, bodyProfile string) (string, error) {
	q := r.URL.Query().Get("profile")
	if q != "" && bodyProfile != "" && q != bodyProfile {
		return "", errors.New("profile in query and body differ")
	}
	if bodyProfile != "" {
		return cookiesync.ValidateProfile(bodyProfile)
	}
	return cookiesync.ValidateProfile(q)
}

func addCookieProfile(params map[string]any, profile string) {
	if profile != "" {
		params["profile"] = profile
	}
}

func cookieProfileNote(profile string) string {
	if profile == "" {
		return ""
	}
	return " profile=" + profile
}

func (m *Machine) hasCapability(capability string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Contains(m.info.Capabilities, capability)
}

// cookieSites names the sites of an import for the log: at most 10, then how many more.
func cookieSites(cs []proto.BrowserCookie) string {
	seen := map[string]bool{}
	for _, c := range cs {
		seen[strings.TrimPrefix(strings.ToLower(c.Domain), ".")] = true
	}
	list := make([]string, 0, len(seen))
	for d := range seen {
		list = append(list, d)
	}
	sort.Strings(list)
	if len(list) > 10 {
		return strings.Join(list[:10], ",") + fmt.Sprintf(" +%d", len(list)-10)
	}
	return strings.Join(list, ",")
}
