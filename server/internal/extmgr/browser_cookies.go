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
// The route handlers live in internal/extmgr/browserprofiles; this file adapts the manager's machine and request
// context to them.

import (
	"context"
	"net/http"
	"slices"

	"github.com/nwverse/persona/server/internal/extmgr/browserprofiles"
)

type browserProfileTarget struct{ m *Machine }

func (t browserProfileTarget) ID() string                  { return t.m.cfg.ID }
func (t browserProfileTarget) HasCapability(c string) bool { return t.m.hasCapability(c) }
func (t browserProfileTarget) IsOnline() bool              { return t.m.isOnline() }
func (t browserProfileTarget) CallBuiltin(ctx context.Context, method string, params, out any) error {
	return t.m.callBuiltin(ctx, method, params, out)
}

func (h *Manager) browserCookies(w http.ResponseWriter, r *http.Request, m *Machine) {
	browserprofiles.ServeCookies(w, r, browserProfileTarget{m}, byOwnDevice(r.Context()), principalOf(r.Context()).Name,
		func() bool { return h.browserOf(m) != nil }, h.logf)
}

func (h *Manager) profileBrowserCookies(w http.ResponseWriter, r *http.Request, m *Machine) {
	browserprofiles.ServeProfileCookies(w, r, browserProfileTarget{m}, byOwnDevice(r.Context()), principalOf(r.Context()).Name,
		func() bool { return h.browserOf(m) != nil }, h.logf)
}

func (h *Manager) profileBrowserStorageState(w http.ResponseWriter, r *http.Request, m *Machine) {
	browserprofiles.ServeStorageState(w, r, browserProfileTarget{m}, byOwnDevice(r.Context()), principalOf(r.Context()).Name, h.logf)
}

func (m *Machine) hasCapability(capability string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Contains(m.info.Capabilities, capability)
}
