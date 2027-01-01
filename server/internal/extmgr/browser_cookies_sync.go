package extmgr

// Cross-machine encrypted browser cookie sync:
//   - Route: POST /api/v1/machines/{mid}/browser/cookies/sync
//   - Strictly gated by byOwnDevice(r.Context()): never exposed to the assistant, MCP tools, CLI pairing tokens,
//     extensions, watches, or agents.
//   - Uses the ephemeral in-memory AES-256-GCM relay in internal/extmgr/cookiesync (random per-Hub 256-bit key, fresh
//     12-byte nonce per transfer, AAD binding token, source/target machine and profile, and sites, 10 minute max TTL).
//   - Entries are deleted and zeroized immediately upon completion or error; cookies are never persisted to disk or DB,
//     and neither cookie values nor cookie names are ever logged.
//   - Optional source_profile and target_profile select the sidebar remote browser profiles (remote_strict,
//     remote_private_allowed); the empty profile is the existing assistant browser. Non-empty profiles are sent only to
//     nodes advertising nodeproto.RemoteBrowserCookiesV1.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// syncBrowserCookies: POST /api/v1/machines/{mid}/browser/cookies/sync
// Body: {"source_machine_id": "<src>", "source_profile": "", "target_profile": "", "sites": ["example.com"]}
func (h *Manager) syncBrowserCookies(w http.ResponseWriter, r *http.Request, dst *Machine) {
	if !byOwnDevice(r.Context()) {
		writeErr(w, http.StatusForbidden, i18n.Err("hub-browser_cookies.err_forbidden"))
		return
	}
	var in struct {
		SourceMachineID string   `json:"source_machine_id"`
		SourceProfile   string   `json:"source_profile"`
		TargetProfile   string   `json:"target_profile"`
		Sites           []string `json:"sites"`
	}
	if err := decodeJSONBody(w, r, &in, maxCookieSyncBody); err != nil {
		writeBodyErr(w, err, i18n.Err("hub-browser_cookies.err_bad_cookies"))
		return
	}
	srcID := strings.TrimSpace(in.SourceMachineID)
	if srcID == "" {
		writeErr(w, http.StatusBadRequest, errors.New("source_machine_id is required"))
		return
	}
	srcProfile, err := cookiesync.ValidateProfile(in.SourceProfile)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	dstProfile, err := cookiesync.ValidateProfile(in.TargetProfile)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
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
	addCookieProfile(exportParams, srcProfile)
	var exported proto.BrowserCookieExport
	if err := src.callBuiltin(ctx, "browser.cookies.export", exportParams, &exported); err != nil {
		writeErr(w, http.StatusConflict, cookieSyncCallErr(err))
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
		addCookieProfile(listParams, dstProfile)
		if err := dst.callBuiltin(ctx, "browser.cookies.list", listParams, &out); err != nil {
			writeErr(w, http.StatusConflict, cookieSyncCallErr(err))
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
		addCookieProfile(importParams, dstProfile)
		importErr := dst.callBuiltin(ctx, "browser.cookies.import", importParams, &out)
		cookiesync.WipeCookies(toImport)
		toImport = nil
		if importErr != nil {
			writeErr(w, http.StatusConflict, cookieSyncCallErr(importErr))
			return
		}
	}

	h.logf("[%s -> %s] browser cookies sync by %s%s: sites=%s exported=%d imported=%d skipped=%d",
		src.cfg.ID, dst.cfg.ID, principalOf(r.Context()).Name,
		cookieSyncProfileNote(srcProfile, dstProfile), strings.Join(sites, ","), exportedCount, out.Imported, out.Skipped)
	if out.Sites == nil {
		out.Sites = []proto.BrowserCookieSite{}
	}
	writeJSON(w, out)
}

// cookieSyncEndpointAllowed gates one sync endpoint: the assistant browser keeps the existing extension-enabled
// check, while a remote profile is allowed without the ego extension and requires the node capability.
func (h *Manager) cookieSyncEndpointAllowed(m *Machine, profile string) (int, error) {
	if profile == "" {
		if b := h.browserOf(m); b == nil || !b.Enabled {
			return http.StatusNotFound, i18n.Err("hub-browser_cookies.err_off")
		}
		return 0, nil
	}
	if err := cookiesync.CheckCapability(profile, m.hasCapability(nodeproto.RemoteBrowserCookiesV1)); err != nil {
		return http.StatusConflict, i18n.Err("hub-browser_cookies.err_remote_unsupported")
	}
	return 0, nil
}

func cookieSyncCallErr(err error) error {
	if strings.Contains(err.Error(), "unknown method") {
		return i18n.Err("hub-browser_cookies.err_outdated")
	}
	return err
}

func cookieSyncProfileNote(src, dst string) string {
	if src == "" && dst == "" {
		return ""
	}
	return fmt.Sprintf(" profiles=%s->%s", cookieProfileLabel(src), cookieProfileLabel(dst))
}

func cookieProfileLabel(profile string) string {
	if profile == "" {
		return "assistant"
	}
	return profile
}
