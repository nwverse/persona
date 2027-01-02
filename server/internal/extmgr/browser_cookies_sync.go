package extmgr

// Cross-machine encrypted browser cookie sync:
//   - Legacy route: POST /api/v1/machines/{mid}/browser/cookies/sync (assistant browser only; any non-empty profile is
//     refused with 400 so an older Hub cannot silently run a profile request against the assistant jar).
//   - Profile route: POST /api/v1/machines/{mid}/browser/profiles/cookies/sync for cross-profile sync; an older Hub
//     has no such route and answers 404 instead of falling back to the assistant browser.
//   - Strictly gated by byOwnDevice(r.Context()): never exposed to the assistant, MCP tools, CLI pairing tokens,
//     extensions, watches, or agents.
//   - Uses the ephemeral in-memory AES-256-GCM relay in internal/extmgr/cookiesync (random per-Hub 256-bit key, fresh
//     12-byte nonce per transfer, AAD binding token, source/target machine and profile, and sites, 10 minute max TTL).
//   - Entries are deleted and zeroized immediately upon completion or error; cookies are never persisted to disk or DB,
//     and neither cookie values nor cookie names are ever logged.
//   - source_profile and target_profile select the closed browser cookie profile set; the empty profile is the existing
//     assistant browser. A non-empty profile is sent only to a node advertising nodeproto.RemoteBrowserCookiesV1.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/extmgr/cookiesync"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// maxCookieSyncBody bounds a sync request: only machine ids, profiles and site names.
const maxCookieSyncBody = 64 << 10

// syncBrowserCookies serves the legacy assistant-browser sync route.
func (h *Manager) syncBrowserCookies(w http.ResponseWriter, r *http.Request, dst *Machine) {
	if !byOwnDevice(r.Context()) {
		writeErr(w, http.StatusForbidden, i18n.Err("hub-browser_cookies.err_forbidden"))
		return
	}
	h.serveSyncBrowserCookies(w, r, dst, false)
}

// syncProfileBrowserCookies serves the explicit rolling-upgrade-safe profile sync route.
func (h *Manager) syncProfileBrowserCookies(w http.ResponseWriter, r *http.Request, dst *Machine) {
	if !byOwnDevice(r.Context()) {
		writeErr(w, http.StatusForbidden, i18n.Err("hub-browser_cookies.err_forbidden"))
		return
	}
	h.serveSyncBrowserCookies(w, r, dst, true)
}

func (h *Manager) serveSyncBrowserCookies(w http.ResponseWriter, r *http.Request, dst *Machine, profileRoute bool) {
	var in struct {
		SourceMachineID string                     `json:"source_machine_id"`
		SourceProfile   proto.BrowserCookieProfile `json:"source_profile"`
		TargetProfile   proto.BrowserCookieProfile `json:"target_profile"`
		Sites           []string                   `json:"sites"`
	}
	if err := decodeJSONBody(w, r, &in, maxCookieSyncBody); err != nil {
		writeBodyErr(w, err, i18n.Err("hub-browser_cookies.err_bad_cookies"))
		return
	}
	if !profileRoute && (in.SourceProfile != proto.BrowserCookieProfileAssistant || in.TargetProfile != proto.BrowserCookieProfileAssistant) {
		writeErr(w, http.StatusBadRequest, errors.New("source_profile and target_profile require the profiles sync route"))
		return
	}
	srcID := strings.TrimSpace(in.SourceMachineID)
	if srcID == "" {
		writeErr(w, http.StatusBadRequest, errors.New("source_machine_id is required"))
		return
	}
	srcProfile, err := cookiesync.ValidateProfile(string(in.SourceProfile))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	dstProfile, err := cookiesync.ValidateProfile(string(in.TargetProfile))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if profileRoute && !srcProfile.IsRemote() && !dstProfile.IsRemote() {
		writeErr(w, http.StatusBadRequest, errors.New("profiles sync route requires a remote browser profile"))
		return
	}
	if cookiesync.SameEndpoint(srcID, dst.cfg.ID, srcProfile, dstProfile) {
		writeErr(w, http.StatusBadRequest, errors.New("source_machine_id and profile must differ from the target"))
		return
	}
	sites, err := cookiesync.ValidateSites(in.Sites)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}

	if status, err := h.cookieSyncEndpointAllowed(dst, dstProfile); err != nil {
		writeErr(w, status, err)
		return
	}
	if !dst.isOnline() {
		writeErr(w, http.StatusConflict, i18n.Err("hub-browser_cookies.err_offline"))
		return
	}
	src := h.localMachine(srcID)
	if src == nil {
		writeErr(w, http.StatusNotFound, errors.New("unknown source machine"))
		return
	}
	if status, err := h.cookieSyncEndpointAllowed(src, srcProfile); err != nil {
		writeErr(w, status, err)
		return
	}
	if !src.isOnline() {
		writeErr(w, http.StatusConflict, i18n.Err("hub-browser_cookies.err_offline"))
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute+15*time.Second)
	defer cancel()

	exportParams := map[string]any{"sites": sites}
	cookiesync.AddProfileParam(exportParams, srcProfile)
	var exported proto.BrowserCookieExport
	if err := src.callBuiltin(ctx, "browser.cookies.export", exportParams, &exported); err != nil {
		writeErr(w, http.StatusConflict, cookiesync.CallError(err))
		return
	}
	if err := cookiesync.VerifyExportedCookies(exported.Cookies, sites); err != nil {
		cookiesync.WipeCookies(exported.Cookies)
		exported.Cookies = nil
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	exportedCount := len(exported.Cookies)

	var out proto.BrowserCookies
	if exportedCount == 0 {
		listParams := map[string]any{}
		cookiesync.AddProfileParam(listParams, dstProfile)
		if err := dst.callBuiltin(ctx, "browser.cookies.list", listParams, &out); err != nil {
			writeErr(w, http.StatusConflict, cookiesync.CallError(err))
			return
		}
	} else {
		plain, err := json.Marshal(exported.Cookies)
		cookiesync.WipeCookies(exported.Cookies)
		exported.Cookies = nil
		if err != nil {
			writeErr(w, http.StatusInternalServerError, errors.New("failed to prepare cookie sync payload"))
			return
		}
		tok, err := h.cookieSync.Put(plain, src.cfg.ID, dst.cfg.ID, srcProfile, dstProfile, sites, cookiesync.MaxTTL)
		clear(plain)
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, err)
			return
		}
		defer h.cookieSync.Delete(tok)

		decrypted, err := h.cookieSync.Take(tok, src.cfg.ID, dst.cfg.ID, srcProfile, dstProfile, sites)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		var toImport []proto.BrowserCookie
		unmarshalErr := json.Unmarshal(decrypted, &toImport)
		clear(decrypted)
		if unmarshalErr != nil {
			writeErr(w, http.StatusInternalServerError, errors.New("failed to decode cookie sync payload"))
			return
		}
		importParams := map[string]any{"cookies": toImport}
		cookiesync.AddProfileParam(importParams, dstProfile)
		importErr := dst.callBuiltin(ctx, "browser.cookies.import", importParams, &out)
		cookiesync.WipeCookies(toImport)
		toImport = nil
		if importErr != nil {
			writeErr(w, http.StatusConflict, cookiesync.CallError(importErr))
			return
		}
	}

	h.logf("[%s -> %s] browser cookies sync by %s%s: sites=%s exported=%d imported=%d skipped=%d",
		src.cfg.ID, dst.cfg.ID, principalOf(r.Context()).Name,
		cookiesync.SyncProfileNote(srcProfile, dstProfile), strings.Join(sites, ","), exportedCount, out.Imported, out.Skipped)
	if out.Sites == nil {
		out.Sites = []proto.BrowserCookieSite{}
	}
	writeJSON(w, out)
}

// cookieSyncEndpointAllowed gates one sync endpoint: the assistant browser keeps the existing extension-enabled
// check, while a remote profile is allowed without the ego extension and requires the node capability.
func (h *Manager) cookieSyncEndpointAllowed(m *Machine, profile proto.BrowserCookieProfile) (int, error) {
	switch profile {
	case proto.BrowserCookieProfileAssistant:
		if b := h.browserOf(m); b == nil || !b.Enabled {
			return http.StatusNotFound, i18n.Err("hub-browser_cookies.err_off")
		}
		return 0, nil
	case proto.BrowserCookieProfileRemoteStrict, proto.BrowserCookieProfileRemotePrivateAllowed:
		if err := cookiesync.CheckCapability(profile, m.hasCapability(nodeproto.RemoteBrowserCookiesV1)); err != nil {
			return http.StatusConflict, i18n.Err("hub-browser_cookies.err_remote_unsupported")
		}
		return 0, nil
	default:
		return http.StatusBadRequest, errors.New("browser.cookies: unknown profile")
	}
}
