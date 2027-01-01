package local

// Playwright-compatible storage state import for the sidebar remote browser profiles: validates the payload with
// internal/browsercookies, imports cookies through the existing remote cookie helpers, and for each origin with
// localStorage entries opens an isolated ephemeral target on the same pipe-backed CDP connection (no TCP debugging
// port, no assistant browser extension). Fetch interception on that target fulfills every request locally with an
// empty 200 text/html document, so navigation never reaches the network or the remote proxy, and localStorage is
// written through parameterized DOMStorage.setDOMStorageItem calls without interpolating untrusted strings into JS.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/browsercookies"
	"github.com/nwverse/persona/server/internal/browsercookieswire"
	"github.com/nwverse/persona/server/internal/proto"
)

type cdpSessionEvent struct {
	method string
	params json.RawMessage
}

func (host *Host) remoteStorageStateImport(ctx context.Context, profile proto.BrowserCookieProfile, p proto.BrowserStorageStateImportParams, logf func(string, ...any)) (*proto.BrowserStorageStateImportResult, error) {
	validated, err := browsercookies.ValidateStorageState(proto.BrowserStorageState{Sites: p.Sites, Cookies: p.Cookies, Origins: p.Origins})
	if err != nil {
		return nil, err
	}
	now := time.Now()
	var cdpList []browsercookieswire.CDPCookie
	if len(validated.Cookies) > 0 {
		cdpList, _ = browsercookies.ToCDP(validated.Cookies, now)
		persistRemoteSessionCookies(cdpList, now)
	}
	var out *proto.BrowserStorageStateImportResult
	err = host.withRemoteCDP(ctx, logf, func(conn *cdpConn) error {
		importedCookies := 0
		if len(cdpList) > 0 {
			for attempt := 0; attempt < 3; attempt++ {
				if err := remoteSetCookies(ctx, conn, cdpList, logf); err != nil {
					return err
				}
				if waitRemoteCookies(ctx, conn, cdpList) {
					break
				}
			}
			importedCookies = len(cdpList)
		}
		importedOrigins := 0
		importedKeys := 0
		for _, origin := range validated.Origins {
			if len(origin.LocalStorage) == 0 {
				continue
			}
			canonical, err := remoteImportOriginLocalStorage(ctx, conn, origin.Origin, origin.LocalStorage)
			if err != nil {
				return err
			}
			appendStoredStorageOrigin(host.remote.allowPrivate, canonical)
			importedOrigins++
			importedKeys += len(origin.LocalStorage)
		}
		allCookies, err := remoteGetAllCookies(ctx, conn)
		if err != nil {
			return err
		}
		out = &proto.BrowserStorageStateImportResult{
			Sites:               browsercookies.SitesOf(browsercookies.RawCookiesOf(allCookies)),
			ImportedCookies:     importedCookies,
			ImportedOrigins:     importedOrigins,
			ImportedStorageKeys: importedKeys,
			Profile:             profile,
		}
		return nil
	})
	return out, err
}

func remoteImportOriginLocalStorage(ctx context.Context, conn *cdpConn, origin string, items []browsercookieswire.StorageStateItem) (string, error) {
	wantOrigin, ok := canonicalRequestOrigin(origin)
	if !ok {
		return "", errors.New("could not load an isolated origin document")
	}
	var created struct {
		TargetID string `json:"targetId"`
	}
	createErr := conn.call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}, &created)
	if created.TargetID != "" {
		defer closeRemoteTarget(ctx, conn, created.TargetID)
	}
	if createErr != nil || created.TargetID == "" {
		return "", errors.New("could not open an isolated remote browser page")
	}
	var attach struct {
		SessionID string `json:"sessionId"`
	}
	if err := conn.call(ctx, "", "Target.attachToTarget", map[string]any{
		"targetId": created.TargetID,
		"flatten":  true,
	}, &attach); err != nil || attach.SessionID == "" {
		return "", errors.New("could not attach an isolated remote browser page")
	}
	events := make(chan cdpSessionEvent, 256)
	unwatch, err := conn.watchSession(attach.SessionID, func(method string, params json.RawMessage) {
		select {
		case events <- cdpSessionEvent{method: method, params: params}:
		default:
		}
	})
	if err != nil {
		return "", errors.New("could not watch an isolated remote browser page")
	}
	watchCtx, cancelWatch := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	loadCh := make(chan struct{}, 1)
	failCh := make(chan struct{}, 1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-watchCtx.Done():
				return
			case ev := <-events:
				switch ev.method {
				case "Fetch.requestPaused":
					if err := fulfillIsolatedRequest(watchCtx, conn, attach.SessionID, wantOrigin, ev.params); err != nil {
						select {
						case failCh <- struct{}{}:
						default:
						}
					}
				case "Page.loadEventFired":
					select {
					case loadCh <- struct{}{}:
					default:
					}
				}
			}
		}
	}()
	defer func() {
		cancelWatch()
		unwatch()
		wg.Wait()
	}()
	if err := conn.call(ctx, attach.SessionID, "Page.enable", nil, nil); err != nil {
		return "", errors.New("could not prepare an isolated remote browser page")
	}
	if err := conn.call(ctx, attach.SessionID, "DOMStorage.enable", nil, nil); err != nil {
		return "", errors.New("could not prepare isolated origin storage")
	}
	if err := conn.call(ctx, attach.SessionID, "Fetch.enable", map[string]any{
		"patterns": []map[string]any{{"urlPattern": "*", "requestStage": "Request"}},
	}, nil); err != nil {
		return "", errors.New("could not guard an isolated remote browser page")
	}
	var nav struct {
		FrameID   string `json:"frameId"`
		ErrorText string `json:"errorText"`
	}
	if err := conn.call(ctx, attach.SessionID, "Page.navigate", map[string]any{"url": wantOrigin}, &nav); err != nil || nav.ErrorText != "" {
		return "", errors.New("could not load an isolated origin document")
	}
	select {
	case <-loadCh:
	case <-failCh:
		return "", errors.New("could not answer an isolated origin document locally")
	case <-ctx.Done():
		return "", errors.New("could not load an isolated origin document in time")
	}
	for _, item := range items {
		if err := conn.call(ctx, attach.SessionID, "DOMStorage.setDOMStorageItem", map[string]any{
			"storageId": map[string]any{"securityOrigin": wantOrigin, "isLocalStorage": true},
			"key":       item.Name,
			"value":     item.Value,
		}, nil); err != nil {
			return "", errors.New("could not write localStorage for an origin")
		}
	}
	return wantOrigin, nil
}

func closeRemoteTarget(ctx context.Context, conn *cdpConn, targetID string) {
	cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = conn.call(cleanCtx, "", "Target.closeTarget", map[string]any{"targetId": targetID}, nil)
}

// remoteStorageOriginsFile resolves the per-policy sidecar that records exact origins whose localStorage was
// imported through browser.storage_state.import. It stores origin names only, never storage values, so a later
// per-site clear can target cookie-less subdomains and non-default ports that cookie-domain synthesis cannot see.
var remoteStorageOriginsFile = func(allowPrivate bool) (string, error) {
	dir, err := remoteProfileDir(allowPrivate)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "persona", "storage-state-origins.json"), nil
}

// maxStoredStorageOrigins bounds the sidecar entries; on overflow the most recently imported origins are kept.
const maxStoredStorageOrigins = 512

// maxStoredStorageOriginsBytes bounds how much of a sidecar is read so an oversized or corrupt file cannot cause
// unbounded memory growth. A legitimate capped sidecar is far smaller.
const maxStoredStorageOriginsBytes = 256 << 10

type storedStorageOrigins struct {
	Origins []string `json:"origins"`
}

// loadStoredStorageOrigins reads the sidecar with a bounded read. It reports ok=false when the file is missing,
// oversized or corrupt; callers treat that as "no usable metadata" and never create a file merely to read.
func loadStoredStorageOrigins(path string) (origins []string, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxStoredStorageOriginsBytes+1))
	if err != nil || len(data) > maxStoredStorageOriginsBytes {
		return nil, false
	}
	var stored storedStorageOrigins
	if json.Unmarshal(data, &stored) != nil {
		return nil, false
	}
	return stored.Origins, true
}

func readStoredStorageOrigins(allowPrivate bool) []string {
	path, err := remoteStorageOriginsFile(allowPrivate)
	if err != nil {
		return nil
	}
	origins, _ := loadStoredStorageOrigins(path)
	return origins
}

// writeStoredStorageOrigins atomically replaces the sidecar with 0600 content in the 0700 profile directory.
func writeStoredStorageOrigins(path string, origins []string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(storedStorageOrigins{Origins: origins})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".storage-state-origins-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// appendStoredStorageOrigin merges one canonical origin into the sidecar, moving an existing entry to the most recent
// position and retaining only the newest maxStoredStorageOrigins entries. The write is atomic.
func appendStoredStorageOrigin(allowPrivate bool, origin string) {
	if origin == "" {
		return
	}
	path, err := remoteStorageOriginsFile(allowPrivate)
	if err != nil {
		return
	}
	existing, _ := loadStoredStorageOrigins(path)
	origins := make([]string, 0, len(existing)+1)
	for _, old := range existing {
		if old != origin {
			origins = append(origins, old)
		}
	}
	origins = append(origins, origin)
	if len(origins) > maxStoredStorageOrigins {
		origins = origins[len(origins)-maxStoredStorageOrigins:]
	}
	_ = writeStoredStorageOrigins(path, origins)
}

// pruneStoredStorageOrigins removes exactly the origins whose clearDataForOrigin call succeeded. When clearAll is true
// and every origin clear succeeded, the sidecar is removed entirely (a missing file is a clean no-op). Otherwise it is
// rewritten atomically with the origins that were not successfully cleared, preserving other sites and failed entries.
func pruneStoredStorageOrigins(allowPrivate bool, cleared map[string]bool, clearAll bool, clearFailed bool) {
	path, err := remoteStorageOriginsFile(allowPrivate)
	if err != nil {
		return
	}
	if clearAll && !clearFailed {
		_ = os.Remove(path) // os.ErrNotExist is a clean no-op; nothing is created
		return
	}
	stored, ok := loadStoredStorageOrigins(path)
	if !ok {
		return // missing, oversized or corrupt: leave it untouched rather than creating or truncating
	}
	kept := make([]string, 0, len(stored))
	changed := false
	for _, origin := range stored {
		if cleared[origin] {
			changed = true
			continue
		}
		kept = append(kept, origin)
	}
	if !changed {
		return
	}
	_ = writeStoredStorageOrigins(path, kept)
}

func canonicalRequestOrigin(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", false
	}
	port := u.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		host += ":" + port
	}
	return scheme + "://" + host, true
}

func fulfillIsolatedRequest(ctx context.Context, conn *cdpConn, session, wantOrigin string, params json.RawMessage) error {
	var r struct {
		RequestID    string `json:"requestId"`
		ResourceType string `json:"resourceType"`
		Request      struct {
			URL string `json:"url"`
		} `json:"request"`
	}
	if json.Unmarshal(params, &r) != nil || r.RequestID == "" {
		return errors.New("invalid isolated page request event")
	}
	gotOrigin, originOK := canonicalRequestOrigin(r.Request.URL)
	if r.ResourceType == "Document" && originOK && gotOrigin == wantOrigin {
		return conn.call(ctx, session, "Fetch.fulfillRequest", map[string]any{
			"requestId":       r.RequestID,
			"responseCode":    200,
			"responseHeaders": []map[string]any{{"name": "Content-Type", "value": "text/html; charset=utf-8"}},
			"body":            "",
		}, nil)
	}
	return conn.call(ctx, session, "Fetch.failRequest", map[string]any{
		"requestId":   r.RequestID,
		"errorReason": "BlockedByClient",
	}, nil)
}
