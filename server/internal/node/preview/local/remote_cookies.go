package local

// Cookie management for the sidebar remote browser profiles (remote_strict and remote_private_allowed,
// docs/web/preview.md "Remote URL browser"). It reuses the Host's existing --remote-debugging-pipe connection when
// that profile's Chromium is running, and otherwise launches a transient headless pipe-mode Chromium against the
// same durable 0700 profile under the Host mutex, performs the cookie call and stops it. No TCP debugging port is
// ever opened. All site validation, normalization, export filtering, clear scoping and CDP conversion come from
// internal/browsercookies so the assistant browser and remote profiles share one rule set.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/browsercookies"
	"github.com/nwverse/persona/server/internal/browsercookieswire"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	remoteCookieBatchMax = 200
	// remoteSessionCookieTTL bounds how long an imported session cookie (Expires 0) stays in the durable remote
	// browser profile. Chromium drops non-persistent session cookies when a transient headless invocation closes, so
	// an idle profile would otherwise lose the sign-in immediately after import returned success.
	remoteSessionCookieTTL = 30 * 24 * time.Hour
)

// RemoteCookiesForCall routes a built-in browser.cookies.* call (and browser.storage_state.import) with a non-empty
// profile to the remote adapter and reports handled=false for every other method and for the empty assistant-browser
// profile.
func (h *Hosts) RemoteCookiesForCall(ctx context.Context, id, method string, params json.RawMessage, logf func(string, ...any)) (any, bool, error) {
	if id != "ego" || len(params) == 0 || !(strings.HasPrefix(method, "cookies.") || method == "storage_state.import") {
		return nil, false, nil
	}
	var p proto.BrowserCookiesParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, true, err
	}
	if p.Profile == proto.BrowserCookieProfileAssistant {
		return nil, false, nil
	}
	out, err := h.RemoteCookies(ctx, "browser."+method, params, logf)
	return out, true, err
}

// RemoteCookiesJSONForCall is RemoteCookiesForCall with the answer marshalled for plugin.node.call.
func (h *Hosts) RemoteCookiesJSONForCall(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, bool, error) {
	out, ok, err := h.RemoteCookiesForCall(ctx, id, method, params, nil)
	if !ok || err != nil {
		return nil, ok, err
	}
	raw, err := json.Marshal(out)
	return raw, true, err
}

// RemoteCookies serves browser.cookies.* and browser.storage_state.import for a non-empty remote profile. The empty
// assistant-browser profile never reaches here: the node's builtin routing keeps it on the existing ego/linux-cdp path.
func (h *Hosts) RemoteCookies(ctx context.Context, method string, params json.RawMessage, logf func(string, ...any)) (any, error) {
	h.init()
	var p proto.BrowserCookiesParams
	var sp proto.BrowserStorageStateImportParams
	profileRaw := proto.BrowserCookieProfile("")
	if method == "browser.storage_state.import" {
		if len(params) > 0 {
			if err := json.Unmarshal(params, &sp); err != nil {
				return nil, err
			}
		}
		profileRaw = sp.Profile
	} else if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		profileRaw = p.Profile
	}
	profile, err := browsercookies.ValidateCookieProfile(string(profileRaw))
	if err != nil {
		return nil, err
	}
	var host *Host
	switch profile {
	case proto.BrowserCookieProfileRemoteStrict:
		host = &h.remote
	case proto.BrowserCookieProfileRemotePrivateAllowed:
		host = &h.remotePrivate
	case proto.BrowserCookieProfileAssistant:
		return nil, fmt.Errorf("browser.cookies: profile %q is not a remote browser profile", profileRaw)
	default:
		return nil, fmt.Errorf("browser.cookies: unknown profile %q", profileRaw)
	}
	if host.remote == nil || host.remote.allowPrivate != (profile == proto.BrowserCookieProfileRemotePrivateAllowed) {
		return nil, errors.New("browser.cookies: remote browser host is unavailable")
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	switch method {
	case "browser.cookies.list":
		return host.remoteCookiesList(ctx, profile, logf)
	case "browser.cookies.import":
		return host.remoteCookiesImport(ctx, profile, p.Cookies, logf)
	case "browser.cookies.clear":
		return host.remoteCookiesClear(ctx, profile, p.Sites, p.All, p.IncludeStorage, logf)
	case "browser.cookies.export":
		return host.remoteCookiesExport(ctx, profile, p.Sites, logf)
	case "browser.storage_state.import":
		return host.remoteStorageStateImport(ctx, profile, sp, logf)
	default:
		return nil, fmt.Errorf("unknown method %s", method)
	}
}

func (host *Host) remoteCookiesList(ctx context.Context, profile proto.BrowserCookieProfile, logf func(string, ...any)) (*proto.BrowserCookies, error) {
	var out *proto.BrowserCookies
	err := host.withRemoteCDP(ctx, logf, func(conn *cdpConn) error {
		all, err := remoteGetAllCookies(ctx, conn)
		if err != nil {
			return err
		}
		out = &proto.BrowserCookies{Sites: browsercookies.SitesOf(browsercookies.RawCookiesOf(all)), Profile: profile}
		return nil
	})
	return out, err
}

func (host *Host) remoteCookiesExport(ctx context.Context, profile proto.BrowserCookieProfile, sites []string, logf func(string, ...any)) (*proto.BrowserCookieExport, error) {
	validated, err := browsercookies.ValidateExportSites(sites)
	if err != nil {
		return nil, err
	}
	var out *proto.BrowserCookieExport
	err = host.withRemoteCDP(ctx, logf, func(conn *cdpConn) error {
		all, err := remoteGetAllCookies(ctx, conn)
		if err != nil {
			return err
		}
		out = &proto.BrowserCookieExport{
			Cookies: browsercookies.FilterExportCookies(all, validated, time.Now()),
			Profile: profile,
		}
		return nil
	})
	return out, err
}

func (host *Host) remoteCookiesImport(ctx context.Context, profile proto.BrowserCookieProfile, cookies []proto.BrowserCookie, logf func(string, ...any)) (*proto.BrowserCookies, error) {
	if len(cookies) == 0 {
		return nil, errors.New("no cookies to import")
	}
	if len(cookies) > browsercookies.MaxImport {
		return nil, fmt.Errorf("at most %d cookies may be imported at once", browsercookies.MaxImport)
	}
	now := time.Now()
	cdpList, skipped := browsercookies.ToCDP(cookies, now)
	if len(cdpList) == 0 {
		return nil, errors.New("no valid cookies to import: all were expired or malformed")
	}
	persistRemoteSessionCookies(cdpList, now)
	var out *proto.BrowserCookies
	err := host.withRemoteCDP(ctx, logf, func(conn *cdpConn) error {
		for attempt := 0; attempt < 3; attempt++ {
			if err := remoteSetCookies(ctx, conn, cdpList, logf); err != nil {
				return err
			}
			if waitRemoteCookies(ctx, conn, cdpList) {
				break
			}
		}
		all, err := remoteGetAllCookies(ctx, conn)
		if err != nil {
			return err
		}
		out = &proto.BrowserCookies{
			Sites:    browsercookies.SitesOf(browsercookies.RawCookiesOf(all)),
			Imported: len(cdpList),
			Skipped:  skipped,
			Profile:  profile,
		}
		return nil
	})
	return out, err
}

func (host *Host) remoteCookiesClear(ctx context.Context, profile proto.BrowserCookieProfile, sites []string, all, includeStorage bool, logf func(string, ...any)) (*proto.BrowserCookies, error) {
	normalized := browsercookies.NormalizeClearSites(sites)
	if !all && len(normalized) == 0 {
		return nil, errors.New("specify sites to clear or set all=true")
	}
	var out *proto.BrowserCookies
	err := host.withRemoteCDP(ctx, logf, func(conn *cdpConn) error {
		removed, clearedOrigins, err := remoteClearCookies(ctx, conn, normalized, all, includeStorage, host.remote.allowPrivate, logf)
		if err != nil {
			return err
		}
		allCookies, err := remoteGetAllCookies(ctx, conn)
		if err != nil {
			return err
		}
		out = &proto.BrowserCookies{
			Sites:          browsercookies.SitesOf(browsercookies.RawCookiesOf(allCookies)),
			Removed:        removed,
			ClearedOrigins: clearedOrigins,
			Profile:        profile,
		}
		return nil
	})
	return out, err
}

// persistRemoteSessionCookies gives imported session cookies a bounded persistent expiry so Chromium writes them to
// the profile cookie store before the transient headless invocation closes. Playwright encodes session cookies as
// expires: -1 and the Persona/CDP legacy representation uses 0; both mean non-persistent.
func persistRemoteSessionCookies(cookies []browsercookieswire.CDPCookie, now time.Time) {
	expires := float64(now.Add(remoteSessionCookieTTL).Unix())
	for i := range cookies {
		if cookies[i].Expires <= 0 {
			cookies[i].Expires = expires
		}
	}
}

// withRemoteCDP runs fn on the Host's running browser connection, or on a transient headless pipe-mode browser
// launched for this call. The Host mutex stays held while the running browser is used so a concurrent Close or idle
// timer cannot stop it mid-call, and a transient launch is serialized with Open through Host.starting.
func (host *Host) withRemoteCDP(ctx context.Context, logf func(string, ...any), fn func(*cdpConn) error) error {
	for {
		host.mu.Lock()
		if host.closed {
			host.mu.Unlock()
			return context.Canceled
		}
		if b := host.b; b != nil && b.alive() {
			err := fn(b.cdp)
			host.mu.Unlock()
			return err
		}
		if wait := host.starting; wait != nil {
			host.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		done := make(chan struct{})
		host.starting = done
		host.mu.Unlock()
		err := host.withTransientCDP(ctx, logf, fn)
		host.mu.Lock()
		host.starting = nil
		closed := host.closed
		close(done)
		host.mu.Unlock()
		if err == nil && closed {
			return context.Canceled
		}
		return err
	}
}

func (host *Host) withTransientCDP(ctx context.Context, logf func(string, ...any), fn func(*cdpConn) error) error {
	if host.remote == nil {
		return errors.New("browser.cookies: remote browser host is unavailable")
	}
	profile, err := remoteProfileFor(host.remote.allowPrivate)
	if err != nil {
		return fmt.Errorf("the remote browser's profile folder: %w", err)
	}
	bin, err := findBrowser()
	if err != nil {
		return err
	}
	b, err := startBrowserProcess(ctx, bin, browserArgs(profile.Dir), nil)
	if err != nil {
		return err
	}
	defer b.stop()
	if err := fn(b.cdp); err != nil {
		logf("remote cookies: transient browser call failed for %s", host.remote.allowPrivate)
		return err
	}
	// Ask Chromium to close gracefully so it flushes the profile's cookie store to disk before the pipe closes.
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = b.cdp.call(closeCtx, "", "Browser.close", map[string]any{}, nil)
	return nil
}

// withRemoteCDPTab creates a temporary about:blank target, runs fn on its attached session, and always closes it.
func withRemoteCDPTab(ctx context.Context, conn *cdpConn, fn func(tabSID string) error) error {
	var created struct {
		TargetID string `json:"targetId"`
	}
	if err := conn.call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}, &created); err != nil {
		return err
	}
	if created.TargetID == "" {
		return errors.New("create ephemeral cookie tab: empty targetId")
	}
	defer func() {
		cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = conn.call(cleanCtx, "", "Target.closeTarget", map[string]any{"targetId": created.TargetID}, nil)
	}()
	var attach struct {
		SessionID string `json:"sessionId"`
	}
	if err := conn.call(ctx, "", "Target.attachToTarget", map[string]any{
		"targetId": created.TargetID,
		"flatten":  true,
	}, &attach); err != nil {
		return err
	}
	return fn(attach.SessionID)
}

func remoteGetAllCookies(ctx context.Context, conn *cdpConn) ([]browsercookieswire.CDPFullCookie, error) {
	var resp struct {
		Cookies []browsercookieswire.CDPFullCookie `json:"cookies"`
	}
	if err := conn.call(ctx, "", "Storage.getCookies", map[string]any{}, &resp); err == nil {
		return resp.Cookies, nil
	}
	resp.Cookies = nil
	err := withRemoteCDPTab(ctx, conn, func(tabSID string) error {
		return conn.call(ctx, tabSID, "Network.getAllCookies", map[string]any{}, &resp)
	})
	if err != nil {
		return nil, errors.New("could not read cookies from the remote browser profile")
	}
	return resp.Cookies, nil
}

func remoteSetCookies(ctx context.Context, conn *cdpConn, cookies []browsercookieswire.CDPCookie, logf func(string, ...any)) error {
	for i := 0; i < len(cookies); i += remoteCookieBatchMax {
		end := min(i+remoteCookieBatchMax, len(cookies))
		batch := cookies[i:end]
		if err := conn.call(ctx, "", "Storage.setCookies", map[string]any{"cookies": batch}, nil); err != nil {
			if tabErr := withRemoteCDPTab(ctx, conn, func(tabSID string) error {
				return conn.call(ctx, tabSID, "Network.setCookies", map[string]any{"cookies": batch}, nil)
			}); tabErr != nil {
				// Never return raw CDP errors: they may echo cookie attributes or values.
				logf("remote cookies: setCookies failed for batch of %d", len(batch))
				return errors.New("could not import cookies into the remote browser profile")
			}
		}
	}
	return nil
}

func remoteClearCookies(ctx context.Context, conn *cdpConn, sites []string, clearAll, includeStorage, allowPrivate bool, logf func(string, ...any)) (int, int, error) {
	before, err := remoteGetAllCookies(ctx, conn)
	if err != nil {
		return 0, 0, err
	}
	clearedOrigins := 0
	if includeStorage {
		importedOrigins := readStoredStorageOrigins(allowPrivate)
		origins := browsercookies.StorageStateClearOrigins(before, sites, clearAll, importedOrigins)
		cleared, clearErr := remoteClearOriginStorage(ctx, conn, origins, clearAll, logf)
		clearedSet := make(map[string]bool, len(cleared))
		for _, origin := range cleared {
			clearedSet[origin] = true
		}
		// Prune only origins whose CDP clear succeeded; on a partial failure the failed and remaining entries stay.
		pruneStoredStorageOrigins(allowPrivate, clearedSet, clearAll, clearErr != nil)
		if clearErr != nil {
			return 0, 0, clearErr
		}
		clearedOrigins = len(cleared)
	}
	if clearAll {
		if err := conn.call(ctx, "", "Storage.clearCookies", map[string]any{}, nil); err == nil {
			return len(before), clearedOrigins, nil
		}
		removed := 0
		err := withRemoteCDPTab(ctx, conn, func(tabSID string) error {
			for _, c := range before {
				if c.Domain == "" {
					continue
				}
				path := c.Path
				if path == "" {
					path = "/"
				}
				if delErr := conn.call(ctx, tabSID, "Network.deleteCookies", map[string]any{
					"name":   c.Name,
					"domain": c.Domain,
					"path":   path,
				}, nil); delErr != nil {
					return delErr
				}
				removed++
			}
			return nil
		})
		if err != nil {
			logf("remote cookies: clear all failed")
			return 0, 0, errors.New("could not clear cookies in the remote browser profile")
		}
		return removed, clearedOrigins, nil
	}

	var toDelete []browsercookieswire.CDPFullCookie
	for _, c := range before {
		if browsercookies.DomainMatchesClearSite(c.Domain, sites) {
			toDelete = append(toDelete, c)
		}
	}
	if len(toDelete) == 0 {
		return 0, clearedOrigins, nil
	}
	removed := 0
	err = withRemoteCDPTab(ctx, conn, func(tabSID string) error {
		for _, c := range toDelete {
			path := c.Path
			if path == "" {
				path = "/"
			}
			if delErr := conn.call(ctx, tabSID, "Network.deleteCookies", map[string]any{
				"name":   c.Name,
				"domain": c.Domain,
				"path":   path,
			}, nil); delErr != nil {
				return delErr
			}
			removed++
		}
		return nil
	})
	if err != nil {
		logf("remote cookies: clear sites failed")
		return 0, 0, errors.New("could not clear site cookies in the remote browser profile")
	}
	return removed, clearedOrigins, nil
}

// remoteClearOriginStorage revokes origin storage (localStorage, IndexedDB, service workers and cache storage) for
// every discovered origin. Cookie deletion is owned by the dedicated scope-limited cookie cleanup flow
// (Network.deleteCookies, or Storage.clearCookies for all=true), not by this origin call. With clearAll it also asks
// Chromium to clear "*" where the build supports it.
// It returns the exact origins whose clearDataForOrigin call succeeded, so the caller can prune only those from the
// persisted import metadata; a failed origin is never reported as cleared.
func remoteClearOriginStorage(ctx context.Context, conn *cdpConn, origins []string, clearAll bool, logf func(string, ...any)) ([]string, error) {
	cleared := make([]string, 0, len(origins))
	err := withRemoteCDPTab(ctx, conn, func(tabSID string) error {
		for _, origin := range origins {
			if err := conn.call(ctx, tabSID, "Storage.clearDataForOrigin", map[string]any{
				"origin":       origin,
				"storageTypes": browsercookieswire.CDPOriginClearStorageTypes,
			}, nil); err != nil {
				logf("remote cookies: clear origin storage failed for %d origins", len(origins))
				return errors.New("could not clear site storage in the remote browser profile")
			}
			cleared = append(cleared, origin)
		}
		if clearAll {
			if err := conn.call(ctx, tabSID, "Storage.clearDataForOrigin", map[string]any{
				"origin":       "*",
				"storageTypes": browsercookieswire.CDPOriginClearStorageTypes,
			}, nil); err != nil {
				logf("remote cookies: wildcard origin storage clear is not supported by this browser")
			}
		}
		return nil
	})
	return cleared, err
}

// waitRemoteCookies waits briefly for Chromium's cookie store to make newly set cookies visible before reading the
// site summary and closing a transient browser; Storage.setCookies can return before the store updates.
func waitRemoteCookies(ctx context.Context, conn *cdpConn, want []browsercookieswire.CDPCookie) bool {
	deadline := time.Now().Add(1500 * time.Millisecond)
	for {
		all, err := remoteGetAllCookies(ctx, conn)
		if err == nil && containsCookies(all, want) {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func containsCookies(all []browsercookieswire.CDPFullCookie, want []browsercookieswire.CDPCookie) bool {
	if len(want) == 0 {
		return true
	}
	have := make(map[string]int, len(all))
	for _, c := range all {
		have[cookieKey(c.Name, c.Domain, c.Path)]++
	}
	for _, c := range want {
		k := cookieKey(c.Name, c.Domain, c.Path)
		if have[k] == 0 {
			return false
		}
		have[k]--
	}
	return true
}

func cookieKey(name, domain, path string) string {
	d := "." + strings.TrimPrefix(strings.ToLower(strings.TrimSpace(domain)), ".")
	if path == "" {
		path = "/"
	}
	return name + "\x00" + d + "\x00" + path
}
