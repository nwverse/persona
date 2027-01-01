package local

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/browsercookieswire"
	"github.com/nwverse/persona/server/internal/proto"
)

type fakeCDPRequest struct {
	ID      int64
	Method  string
	Session string
	Params  map[string]any
}

type fakeCDPEvent struct {
	Session string
	Method  string
	Params  any
}

type fakeCDPResult struct {
	Result any
	Events []fakeCDPEvent
	Error  int
}

type fakeCDPCall struct {
	Method  string
	Session string
	Params  map[string]any
}

type fakeCDP struct {
	mu    sync.Mutex
	conn  *cdpConn
	calls []fakeCDPCall
}

func newFakeCDP(t *testing.T, handler func(fakeCDPRequest) fakeCDPResult) *fakeCDP {
	t.Helper()
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	f := &fakeCDP{conn: newCDPConn(s2cR, c2sW, nil)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		br := bufio.NewReader(c2sR)
		for {
			line, err := readCDPMessage(br)
			if err != nil {
				return
			}
			var raw struct {
				ID        int64           `json:"id"`
				Method    string          `json:"method"`
				SessionID string          `json:"sessionId"`
				Params    json.RawMessage `json:"params"`
			}
			if json.Unmarshal(line, &raw) != nil {
				continue
			}
			var params map[string]any
			_ = json.Unmarshal(raw.Params, &params)
			req := fakeCDPRequest{ID: raw.ID, Method: raw.Method, Session: raw.SessionID, Params: params}
			f.mu.Lock()
			f.calls = append(f.calls, fakeCDPCall{Method: req.Method, Session: req.Session, Params: params})
			f.mu.Unlock()
			res := handler(req)
			write := func(v any) {
				b, _ := json.Marshal(v)
				_, _ = s2cW.Write(append(b, 0))
			}
			if res.Error != 0 {
				write(map[string]any{"id": raw.ID, "error": map[string]any{"code": res.Error, "message": "fake error"}})
			} else {
				result := res.Result
				if result == nil {
					result = map[string]any{}
				}
				write(map[string]any{"id": raw.ID, "result": result})
			}
			for _, ev := range res.Events {
				msg := map[string]any{"method": ev.Method, "params": ev.Params}
				if ev.Session != "" {
					msg["sessionId"] = ev.Session
				}
				write(msg)
			}
		}
	}()
	t.Cleanup(func() {
		_ = c2sW.Close()
		_ = s2cW.Close()
		_ = c2sR.Close()
		_ = s2cR.Close()
		<-done
	})
	return f
}

func (f *fakeCDP) recorded() []fakeCDPCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeCDPCall(nil), f.calls...)
}

func hostsWithFakeCDP(t *testing.T, f *fakeCDP) *Hosts {
	t.Helper()
	metaDir := t.TempDir()
	oldOriginsFile := remoteStorageOriginsFile
	remoteStorageOriginsFile = func(allowPrivate bool) (string, error) {
		policy := "strict"
		if allowPrivate {
			policy = "private"
		}
		return filepath.Join(metaDir, policy, "storage-state-origins.json"), nil
	}
	t.Cleanup(func() { remoteStorageOriginsFile = oldOriginsFile })
	h := &Hosts{}
	h.init()
	b := &previewBrowser{
		name:    "Fake Chrome",
		cdp:     f.conn,
		exited:  make(chan struct{}),
		pages:   map[string]*previewTab{},
		targets: map[string]*previewTab{},
		stop:    func() {},
	}
	h.remote.b = b
	h.remotePrivate.b = b
	return h
}

func rawJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestRemoteStorageStateImportPipe(t *testing.T) {
	var imported []map[string]any
	var fake *fakeCDP
	origin := "https://app.example.com"
	fetchReplies := 0
	fetchEvent := func(requestID, resourceType, url string) fakeCDPEvent {
		return fakeCDPEvent{Session: "session-1", Method: "Fetch.requestPaused", Params: map[string]any{
			"requestId": requestID, "resourceType": resourceType, "request": map[string]any{"url": url},
		}}
	}
	handler := func(req fakeCDPRequest) fakeCDPResult {
		switch req.Method {
		case "Storage.setCookies":
			if cs, ok := req.Params["cookies"].([]any); ok {
				for _, raw := range cs {
					if c, ok := raw.(map[string]any); ok {
						imported = append(imported, c)
					}
				}
			}
			return fakeCDPResult{Result: map[string]any{}}
		case "Storage.getCookies":
			cookies := make([]any, 0, len(imported))
			for _, c := range imported {
				cookies = append(cookies, map[string]any{
					"name": c["name"], "value": c["value"], "domain": c["domain"], "path": c["path"],
					"expires": c["expires"], "session": false, "secure": c["secure"], "httpOnly": c["httpOnly"], "sameSite": c["sameSite"],
				})
			}
			return fakeCDPResult{Result: map[string]any{"cookies": cookies}}
		case "Target.createTarget":
			return fakeCDPResult{Result: map[string]any{"targetId": "target-1"}}
		case "Target.attachToTarget":
			return fakeCDPResult{Result: map[string]any{"sessionId": "session-1"}}
		case "Page.enable", "DOMStorage.enable", "Fetch.enable", "DOMStorage.setDOMStorageItem":
			return fakeCDPResult{Result: map[string]any{}}
		case "Page.navigate":
			fetchReplies = 0
			return fakeCDPResult{
				Result: map[string]any{"frameId": "frame-1"},
				Events: []fakeCDPEvent{
					fetchEvent("req-1", "Document", origin+"/"),
					fetchEvent("req-2", "Script", origin+"/app.js"),
					fetchEvent("req-3", "Document", "https://evil.example.com/"),
					fetchEvent("req-4", "Document", "https://app.example.com:8443/"),
				},
			}
		case "Fetch.fulfillRequest", "Fetch.failRequest":
			fetchReplies++
			res := fakeCDPResult{Result: map[string]any{}}
			if fetchReplies == 4 {
				res.Events = []fakeCDPEvent{{Session: "session-1", Method: "Page.loadEventFired", Params: map[string]any{}}}
			}
			return res
		case "Target.closeTarget":
			return fakeCDPResult{Result: map[string]any{}}
		}
		return fakeCDPResult{Result: map[string]any{}}
	}
	fake = newFakeCDP(t, handler)
	h := hostsWithFakeCDP(t, fake)
	params := proto.BrowserStorageStateImportParams{
		Profile: proto.BrowserCookieProfileRemoteStrict,
		Sites:   []string{"example.com"},
		Cookies: []proto.BrowserCookie{{Name: "sid", Value: "pipe-cookie-s3cr3t", Domain: ".example.com", Path: "/", Secure: true}},
		Origins: []browsercookieswire.StorageStateOrigin{{
			Origin: origin,
			LocalStorage: []browsercookieswire.StorageStateItem{
				{Name: "token", Value: "pipe-ls-s3cr3t"},
				{Name: "flag", Value: "1"},
			},
		}},
	}
	out, handled, err := h.RemoteCookiesForCall(context.Background(), "ego", "storage_state.import", rawJSON(t, params), t.Logf)
	if err != nil || !handled {
		t.Fatalf("storage_state.import handled=%v err=%v", handled, err)
	}
	got, ok := out.(*proto.BrowserStorageStateImportResult)
	if !ok || got.ImportedCookies != 1 || got.ImportedOrigins != 1 || got.ImportedStorageKeys != 2 ||
		got.Profile != proto.BrowserCookieProfileRemoteStrict || len(got.Sites) != 1 || got.Sites[0].Domain != "example.com" {
		t.Fatalf("storage state result = %#v", out)
	}
	calls := fake.recorded()
	var fulfill, closed, deleteCalls int
	var failed []map[string]any
	var setItems []map[string]any
	for _, c := range calls {
		switch c.Method {
		case "Fetch.fulfillRequest":
			fulfill++
			if c.Session != "session-1" || c.Params["requestId"] != "req-1" || c.Params["responseCode"] != 200.0 || c.Params["body"] != "" {
				t.Fatalf("fulfill params = %+v", c)
			}
			headers, _ := c.Params["responseHeaders"].([]any)
			foundType := false
			for _, h := range headers {
				if hm, ok := h.(map[string]any); ok && hm["name"] == "Content-Type" && hm["value"] == "text/html; charset=utf-8" {
					foundType = true
				}
			}
			if !foundType {
				t.Fatalf("fulfill headers = %+v", headers)
			}
		case "Fetch.failRequest":
			failed = append(failed, c.Params)
		case "Fetch.continueRequest":
			t.Fatalf("isolated request was continued instead of failed: %+v", c)
		case "DOMStorage.setDOMStorageItem":
			setItems = append(setItems, c.Params)
		case "Target.closeTarget":
			closed++
			if c.Params["targetId"] != "target-1" {
				t.Fatalf("closed target = %+v", c.Params)
			}
		case "Network.deleteCookies", "Network.setCookies", "Storage.clearDataForOrigin":
			deleteCalls++
		}
	}
	if fulfill != 1 || closed != 1 || deleteCalls != 0 || len(failed) != 3 {
		t.Fatalf("fulfill=%d fail=%d closed=%d unexpected=%d", fulfill, len(failed), closed, deleteCalls)
	}
	for i, params := range failed {
		if params["errorReason"] != "BlockedByClient" {
			t.Fatalf("failRequest %d = %+v", i, params)
		}
	}
	if failed[0]["requestId"] != "req-2" || failed[1]["requestId"] != "req-3" || failed[2]["requestId"] != "req-4" {
		t.Fatalf("failRequest order = %+v", failed)
	}
	if len(setItems) != 2 {
		t.Fatalf("localStorage writes = %+v", setItems)
	}
	for i, want := range []struct{ key, value string }{{"token", "pipe-ls-s3cr3t"}, {"flag", "1"}} {
		p := setItems[i]
		sid, _ := p["storageId"].(map[string]any)
		if p["key"] != want.key || p["value"] != want.value || sid["securityOrigin"] != origin || sid["isLocalStorage"] != true {
			t.Fatalf("localStorage write %d = %+v", i, p)
		}
	}
	if len(imported) != 1 || imported[0]["value"] != "pipe-cookie-s3cr3t" || imported[0]["domain"] != ".example.com" {
		t.Fatalf("imported cookies = %+v", imported)
	}
}

func TestRemoteStorageStateImportClosesTargetOnAttachError(t *testing.T) {
	var closedTarget string
	f := newFakeCDP(t, func(req fakeCDPRequest) fakeCDPResult {
		switch req.Method {
		case "Storage.getCookies":
			return fakeCDPResult{Result: map[string]any{"cookies": []any{}}}
		case "Target.createTarget":
			return fakeCDPResult{Result: map[string]any{"targetId": "target-orphan"}}
		case "Target.attachToTarget":
			return fakeCDPResult{Error: -32000}
		case "Target.closeTarget":
			closedTarget, _ = req.Params["targetId"].(string)
			return fakeCDPResult{Result: map[string]any{}}
		}
		return fakeCDPResult{Result: map[string]any{}}
	})
	h := hostsWithFakeCDP(t, f)
	params := proto.BrowserStorageStateImportParams{
		Profile: proto.BrowserCookieProfileRemoteStrict,
		Sites:   []string{"example.com"},
		Origins: []browsercookieswire.StorageStateOrigin{{
			Origin:       "https://app.example.com",
			LocalStorage: []browsercookieswire.StorageStateItem{{Name: "k", Value: "v"}},
		}},
	}
	_, handled, err := h.RemoteCookiesForCall(context.Background(), "ego", "storage_state.import", rawJSON(t, params), t.Logf)
	if !handled || err == nil {
		t.Fatalf("attach error: handled=%v err=%v, want error", handled, err)
	}
	if closedTarget != "target-orphan" {
		t.Fatalf("orphan target close = %q, want target-orphan", closedTarget)
	}
}

func TestRemoteStorageStateImportRejectsInvalidBeforeBrowser(t *testing.T) {
	f := newFakeCDP(t, func(req fakeCDPRequest) fakeCDPResult {
		t.Errorf("invalid storage state reached browser: %s", req.Method)
		return fakeCDPResult{Result: map[string]any{}}
	})
	h := hostsWithFakeCDP(t, f)
	bad := proto.BrowserStorageStateImportParams{
		Profile: proto.BrowserCookieProfileRemoteStrict,
		Sites:   []string{"example.com"},
		Origins: []browsercookieswire.StorageStateOrigin{{
			Origin:       "https://example.org",
			LocalStorage: []browsercookieswire.StorageStateItem{{Name: "k", Value: "value-s3cr3t"}},
		}},
	}
	out, handled, err := h.RemoteCookiesForCall(context.Background(), "ego", "storage_state.import", rawJSON(t, bad), t.Logf)
	if !handled || err == nil {
		t.Fatalf("invalid storage state = (%v, %v, %v), want handled error", out, handled, err)
	}
	if res, ok := out.(*proto.BrowserStorageStateImportResult); ok && res != nil {
		t.Fatalf("invalid storage state returned a result: %#v", res)
	}
	if strings.Contains(err.Error(), "value-s3cr3t") {
		t.Fatalf("validation error leaked localStorage value: %v", err)
	}
}

func TestRemoteCookiesClearIncludeStoragePipe(t *testing.T) {
	cookies := []browsercookieswire.CDPFullCookie{
		{Name: "sid", Domain: ".www.example.com", Path: "/", Session: true, Secure: true},
		{Name: "other", Domain: "shop.example.org", Path: "/", Session: true},
	}
	var fake *fakeCDP
	var mu sync.Mutex
	handler := func(req fakeCDPRequest) fakeCDPResult {
		mu.Lock()
		defer mu.Unlock()
		switch req.Method {
		case "Storage.getCookies":
			return fakeCDPResult{Result: map[string]any{"cookies": cookies}}
		case "Storage.clearDataForOrigin", "Storage.clearCookies":
			return fakeCDPResult{Result: map[string]any{}}
		case "Target.createTarget":
			return fakeCDPResult{Result: map[string]any{"targetId": "tab-1"}}
		case "Target.attachToTarget":
			return fakeCDPResult{Result: map[string]any{"sessionId": "tab-session"}}
		case "Network.deleteCookies":
			name, _ := req.Params["name"].(string)
			cookies = slices.DeleteFunc(cookies, func(c browsercookieswire.CDPFullCookie) bool { return c.Name == name })
			return fakeCDPResult{Result: map[string]any{}}
		case "Target.closeTarget":
			return fakeCDPResult{Result: map[string]any{}}
		}
		return fakeCDPResult{Result: map[string]any{}}
	}
	fake = newFakeCDP(t, handler)
	h := hostsWithFakeCDP(t, fake)
	params := proto.BrowserCookiesParams{Profile: proto.BrowserCookieProfileRemoteStrict, Sites: []string{"example.com"}, IncludeStorage: true}
	out, handled, err := h.RemoteCookiesForCall(context.Background(), "ego", "cookies.clear", rawJSON(t, params), t.Logf)
	if err != nil || !handled {
		t.Fatalf("clear include_storage handled=%v err=%v", handled, err)
	}
	got, ok := out.(*proto.BrowserCookies)
	if !ok || got.Removed != 1 || got.ClearedOrigins != 4 || got.Profile != proto.BrowserCookieProfileRemoteStrict {
		t.Fatalf("clear result = %#v", out)
	}
	if len(got.Sites) != 1 || got.Sites[0].Domain != "example.org" {
		t.Fatalf("remaining sites = %+v", got.Sites)
	}
	wantOrigins := []string{"http://example.com", "http://www.example.com", "https://example.com", "https://www.example.com"}
	var cleared []string
	var deleteCalls int
	for _, c := range fake.recorded() {
		switch c.Method {
		case "Storage.clearDataForOrigin":
			origin, _ := c.Params["origin"].(string)
			if c.Params["storageTypes"] != browsercookieswire.CDPOriginClearStorageTypes {
				t.Fatalf("storageTypes = %v", c.Params["storageTypes"])
			}
			cleared = append(cleared, origin)
		case "Network.deleteCookies":
			deleteCalls++
		}
	}
	slices.Sort(cleared)
	if !slices.Equal(cleared, wantOrigins) || deleteCalls != 1 {
		t.Fatalf("cleared origins = %q deleteCalls=%d, want %q", cleared, deleteCalls, wantOrigins)
	}
}

func TestRemoteCookiesClearSubdomainOriginTypesSkipCookies(t *testing.T) {
	cookies := []browsercookieswire.CDPFullCookie{
		{Name: "apex", Domain: "example.com", Path: "/", Session: true},
		{Name: "sub", Domain: "app.example.com", Path: "/", Session: true},
	}
	var deletedDomains []string
	handler := func(req fakeCDPRequest) fakeCDPResult {
		switch req.Method {
		case "Storage.getCookies":
			return fakeCDPResult{Result: map[string]any{"cookies": cookies}}
		case "Storage.clearDataForOrigin":
			types, _ := req.Params["storageTypes"].(string)
			if strings.Contains(types, "cookies") {
				t.Errorf("origin storage clear must not clear cookies (parent-domain scope risk): %q", types)
			}
			return fakeCDPResult{Result: map[string]any{}}
		case "Target.createTarget":
			return fakeCDPResult{Result: map[string]any{"targetId": "tab-1"}}
		case "Target.attachToTarget":
			return fakeCDPResult{Result: map[string]any{"sessionId": "tab-session"}}
		case "Network.deleteCookies":
			if domain, _ := req.Params["domain"].(string); domain != "" {
				deletedDomains = append(deletedDomains, domain)
			}
			return fakeCDPResult{Result: map[string]any{}}
		case "Target.closeTarget":
			return fakeCDPResult{Result: map[string]any{}}
		}
		return fakeCDPResult{Result: map[string]any{}}
	}
	fake := newFakeCDP(t, handler)
	h := hostsWithFakeCDP(t, fake)
	params := proto.BrowserCookiesParams{Profile: proto.BrowserCookieProfileRemoteStrict, Sites: []string{"app.example.com"}, IncludeStorage: true}
	out, handled, err := h.RemoteCookiesForCall(context.Background(), "ego", "cookies.clear", rawJSON(t, params), t.Logf)
	if err != nil || !handled {
		t.Fatalf("subdomain clear handled=%v err=%v", handled, err)
	}
	got := out.(*proto.BrowserCookies)
	if got.Removed != 1 {
		t.Fatalf("Removed = %d, want 1 (only the subdomain cookie)", got.Removed)
	}
	slices.Sort(deletedDomains)
	if want := []string{"app.example.com"}; !slices.Equal(deletedDomains, want) {
		t.Fatalf("Network.deleteCookies domains = %q, want %q (apex cookie preserved)", deletedDomains, want)
	}
	if !slices.ContainsFunc(fake.recorded(), func(c fakeCDPCall) bool {
		return c.Method == "Storage.clearDataForOrigin"
	}) {
		t.Fatal("expected origin storage clear calls")
	}
}

func TestRemoteCookiesClearAllIncludeStoragePipe(t *testing.T) {
	cookies := []browsercookieswire.CDPFullCookie{
		{Name: "sid", Domain: ".www.example.com", Path: "/", Session: true, Secure: true},
		{Name: "other", Domain: "shop.example.org", Path: "/", Session: true},
	}
	var mu sync.Mutex
	handler := func(req fakeCDPRequest) fakeCDPResult {
		mu.Lock()
		defer mu.Unlock()
		switch req.Method {
		case "Storage.getCookies":
			return fakeCDPResult{Result: map[string]any{"cookies": cookies}}
		case "Storage.clearCookies":
			cookies = nil
			return fakeCDPResult{Result: map[string]any{}}
		case "Storage.clearDataForOrigin":
			if req.Params["origin"] == "*" {
				return fakeCDPResult{Error: -32000}
			}
			return fakeCDPResult{Result: map[string]any{}}
		case "Target.createTarget":
			return fakeCDPResult{Result: map[string]any{"targetId": "tab-1"}}
		case "Target.attachToTarget":
			return fakeCDPResult{Result: map[string]any{"sessionId": "tab-session"}}
		case "Target.closeTarget":
			return fakeCDPResult{Result: map[string]any{}}
		}
		return fakeCDPResult{Result: map[string]any{}}
	}
	fake := newFakeCDP(t, handler)
	h := hostsWithFakeCDP(t, fake)
	params := proto.BrowserCookiesParams{Profile: proto.BrowserCookieProfileRemotePrivateAllowed, All: true, IncludeStorage: true}
	out, handled, err := h.RemoteCookiesForCall(context.Background(), "ego", "cookies.clear", rawJSON(t, params), t.Logf)
	if err != nil || !handled {
		t.Fatalf("clear all include_storage handled=%v err=%v", handled, err)
	}
	got, ok := out.(*proto.BrowserCookies)
	if !ok || got.Removed != 2 || got.ClearedOrigins != 8 || len(got.Sites) != 0 {
		t.Fatalf("clear all result = %#v", out)
	}
	var origins []string
	sawWildcard := false
	for _, c := range fake.recorded() {
		if c.Method != "Storage.clearDataForOrigin" {
			continue
		}
		if c.Params["storageTypes"] != browsercookieswire.CDPOriginClearStorageTypes {
			t.Fatalf("storageTypes = %v", c.Params["storageTypes"])
		}
		origin, _ := c.Params["origin"].(string)
		if origin == "*" {
			sawWildcard = true
			continue
		}
		origins = append(origins, origin)
	}
	slices.Sort(origins)
	want := []string{
		"http://example.com", "http://example.org", "http://shop.example.org", "http://www.example.com",
		"https://example.com", "https://example.org", "https://shop.example.org", "https://www.example.com",
	}
	if !slices.Equal(origins, want) || !sawWildcard {
		t.Fatalf("all origins = %q wildcard=%v, want %q", origins, sawWildcard, want)
	}
}

func TestRemoteCookiesClearWithoutStorageDoesNotClearOrigins(t *testing.T) {
	handler := func(req fakeCDPRequest) fakeCDPResult {
		switch req.Method {
		case "Storage.getCookies":
			return fakeCDPResult{Result: map[string]any{"cookies": []any{}}}
		case "Storage.clearCookies":
			return fakeCDPResult{Result: map[string]any{}}
		case "Storage.clearDataForOrigin":
			t.Errorf("cookie-only clear called Storage.clearDataForOrigin: %+v", req.Params)
		}
		return fakeCDPResult{Result: map[string]any{}}
	}
	fake := newFakeCDP(t, handler)
	h := hostsWithFakeCDP(t, fake)
	params := proto.BrowserCookiesParams{Profile: proto.BrowserCookieProfileRemoteStrict, All: true}
	out, handled, err := h.RemoteCookiesForCall(context.Background(), "ego", "cookies.clear", rawJSON(t, params), t.Logf)
	if err != nil || !handled {
		t.Fatalf("cookie-only clear handled=%v err=%v", handled, err)
	}
	if got := out.(*proto.BrowserCookies); got.ClearedOrigins != 0 {
		t.Fatalf("cookie-only clear cleared origins: %+v", got)
	}
}

func TestRemoteStorageStateLivePipe(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a browser")
	}
	bin, err := findBrowser()
	if err != nil {
		t.Skipf("no browser here: %v", err)
	}
	t.Setenv(previewBrowserEnv, bin.path)
	remoteStateEnv(t)
	var h Hosts
	t.Cleanup(h.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	origin := "https://app.example.com"
	params := proto.BrowserStorageStateImportParams{
		Profile: proto.BrowserCookieProfileRemoteStrict,
		Sites:   []string{"example.com"},
		Cookies: []proto.BrowserCookie{{Name: "sid", Value: "live-s3cr3t", Domain: ".example.com", Path: "/", Expires: 2_000_000_000, Secure: true}},
		Origins: []browsercookieswire.StorageStateOrigin{{
			Origin:       origin,
			LocalStorage: []browsercookieswire.StorageStateItem{{Name: "token", Value: "live-ls-s3cr3t"}},
		}},
	}
	out, err := h.RemoteCookies(ctx, "browser.storage_state.import", rawJSON(t, params), t.Logf)
	if err != nil {
		t.Fatalf("live storage_state.import: %v", err)
	}
	res, ok := out.(*proto.BrowserStorageStateImportResult)
	if !ok || res.ImportedCookies != 1 || res.ImportedOrigins != 1 || res.ImportedStorageKeys != 1 ||
		len(res.Sites) != 1 || res.Sites[0].Domain != "example.com" || res.Profile != proto.BrowserCookieProfileRemoteStrict {
		t.Fatalf("live storage state result = %#v", out)
	}
	if h.remote.b != nil {
		t.Fatal("an idle storage-state import left a browser running in the Host")
	}
	clearParams := proto.BrowserCookiesParams{Profile: proto.BrowserCookieProfileRemoteStrict, Sites: []string{"example.com"}, IncludeStorage: true}
	clearOut, err := h.RemoteCookies(ctx, "browser.cookies.clear", rawJSON(t, clearParams), t.Logf)
	if err != nil {
		t.Fatalf("live clear include_storage: %v", err)
	}
	cleared, ok := clearOut.(*proto.BrowserCookies)
	if !ok || cleared.Removed != 1 || cleared.ClearedOrigins != 3 || len(cleared.Sites) != 0 {
		t.Fatalf("live clear result = %#v", clearOut)
	}
	running, err := h.remote.acquire(ctx, t.Logf)
	if err != nil {
		t.Fatalf("start running remote browser: %v", err)
	}
	h.remote.release(t.Logf)
	out, err = h.RemoteCookies(ctx, "browser.storage_state.import", rawJSON(t, params), t.Logf)
	if err != nil {
		t.Fatalf("running storage_state.import: %v", err)
	}
	if h.remote.b != running {
		t.Fatal("storage-state import replaced the running remote browser")
	}
	res, ok = out.(*proto.BrowserStorageStateImportResult)
	if !ok || res.ImportedCookies != 1 || res.ImportedOrigins != 1 || res.ImportedStorageKeys != 1 {
		t.Fatalf("running storage state result = %#v", out)
	}
	clearOut, err = h.RemoteCookies(ctx, "browser.cookies.clear", rawJSON(t, clearParams), t.Logf)
	if err != nil {
		t.Fatalf("running clear include_storage: %v", err)
	}
	cleared, ok = clearOut.(*proto.BrowserCookies)
	if !ok || cleared.Removed != 1 || cleared.ClearedOrigins != 3 || len(cleared.Sites) != 0 {
		t.Fatalf("running clear result = %#v", clearOut)
	}
}

func TestPersistRemoteSessionCookiesNormalizesPlaywrightExpiry(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	future := float64(now.Add(time.Hour).Unix())
	cookies := []browsercookieswire.CDPCookie{
		{Name: "negative", Expires: -1}, // Playwright session cookie
		{Name: "zero", Expires: 0},      // legacy Persona session cookie
		{Name: "persistent", Expires: future},
	}
	persistRemoteSessionCookies(cookies, now)
	want := float64(now.Add(remoteSessionCookieTTL).Unix())
	if cookies[0].Expires != want || cookies[1].Expires != want {
		t.Fatalf("session expiries = %v, %v; want %v", cookies[0].Expires, cookies[1].Expires, want)
	}
	if cookies[2].Expires != future {
		t.Fatalf("persistent expiry changed to %v", cookies[2].Expires)
	}
}

func clearOriginsFakeCDP(t *testing.T, cleared *[]string) *fakeCDP {
	t.Helper()
	handler := func(req fakeCDPRequest) fakeCDPResult {
		switch req.Method {
		case "Storage.getCookies":
			return fakeCDPResult{Result: map[string]any{"cookies": []any{}}}
		case "Storage.clearDataForOrigin":
			if origin, ok := req.Params["origin"].(string); ok {
				*cleared = append(*cleared, origin)
			}
			return fakeCDPResult{Result: map[string]any{}}
		case "Target.createTarget":
			return fakeCDPResult{Result: map[string]any{"targetId": "tab-1"}}
		case "Target.attachToTarget":
			return fakeCDPResult{Result: map[string]any{"sessionId": "tab-session"}}
		case "Target.closeTarget":
			return fakeCDPResult{Result: map[string]any{}}
		}
		return fakeCDPResult{Result: map[string]any{}}
	}
	return newFakeCDP(t, handler)
}

func TestRemoteCookiesClearUsesStoredImportedOrigins(t *testing.T) {
	var cleared []string
	fake := clearOriginsFakeCDP(t, &cleared)
	h := hostsWithFakeCDP(t, fake)
	// Imported localStorage origin on a cookie-less subdomain, recorded by the import sidecar.
	appendStoredStorageOrigin(false, "https://app.example.com")
	params := proto.BrowserCookiesParams{Profile: proto.BrowserCookieProfileRemoteStrict, Sites: []string{"example.com"}, IncludeStorage: true}
	out, handled, err := h.RemoteCookiesForCall(context.Background(), "ego", "cookies.clear", rawJSON(t, params), t.Logf)
	if err != nil || !handled {
		t.Fatalf("clear handled=%v err=%v", handled, err)
	}
	if got := out.(*proto.BrowserCookies).ClearedOrigins; got != 3 {
		t.Fatalf("ClearedOrigins = %d, want 3", got)
	}
	slices.Sort(cleared)
	want := []string{"http://example.com", "https://app.example.com", "https://example.com"}
	if !slices.Equal(cleared, want) {
		t.Fatalf("cleared origins = %q, want %q", cleared, want)
	}
}

func TestRemoteCookiesClearSubdomainSkipsStoredApex(t *testing.T) {
	var cleared []string
	fake := clearOriginsFakeCDP(t, &cleared)
	h := hostsWithFakeCDP(t, fake)
	appendStoredStorageOrigin(false, "https://example.com")
	appendStoredStorageOrigin(false, "https://app.example.com")
	params := proto.BrowserCookiesParams{Profile: proto.BrowserCookieProfileRemoteStrict, Sites: []string{"app.example.com"}, IncludeStorage: true}
	if _, handled, err := h.RemoteCookiesForCall(context.Background(), "ego", "cookies.clear", rawJSON(t, params), t.Logf); err != nil || !handled {
		t.Fatalf("clear handled=%v err=%v", handled, err)
	}
	slices.Sort(cleared)
	want := []string{"http://app.example.com", "https://app.example.com"}
	if !slices.Equal(cleared, want) {
		t.Fatalf("subdomain clear origins = %q, want %q", cleared, want)
	}
}

func useTempStorageOriginsFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "persona", "storage-state-origins.json")
	old := remoteStorageOriginsFile
	remoteStorageOriginsFile = func(bool) (string, error) { return path, nil }
	t.Cleanup(func() { remoteStorageOriginsFile = old })
	return path
}

func TestStoredStorageOriginsCapKeepsNewest(t *testing.T) {
	path := useTempStorageOriginsFile(t)
	for i := 0; i < maxStoredStorageOrigins+2; i++ {
		appendStoredStorageOrigin(false, fmt.Sprintf("https://site%04d.example.com", i))
	}
	got := readStoredStorageOrigins(false)
	if len(got) != maxStoredStorageOrigins {
		t.Fatalf("sidecar entries = %d, want %d", len(got), maxStoredStorageOrigins)
	}
	if got[0] != "https://site0002.example.com" || got[len(got)-1] != "https://site0513.example.com" {
		t.Fatalf("cap did not retain the newest entries: first=%q last=%q", got[0], got[len(got)-1])
	}
	// Re-importing an older origin moves it to the most-recent position without growing the cap.
	appendStoredStorageOrigin(false, "https://site0002.example.com")
	got = readStoredStorageOrigins(false)
	if len(got) != maxStoredStorageOrigins || got[len(got)-1] != "https://site0002.example.com" {
		t.Fatalf("recency update failed: len=%d last=%q", len(got), got[len(got)-1])
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("sidecar file missing after append: %v", err)
	}
}

func TestRemoteCookiesClearPrunesOnlyClearedStoredOrigins(t *testing.T) {
	var cleared []string
	fake := clearOriginsFakeCDP(t, &cleared)
	h := hostsWithFakeCDP(t, fake)
	appendStoredStorageOrigin(false, "https://app.example.com")
	appendStoredStorageOrigin(false, "https://other.test")
	params := proto.BrowserCookiesParams{Profile: proto.BrowserCookieProfileRemoteStrict, Sites: []string{"example.com"}, IncludeStorage: true}
	if _, handled, err := h.RemoteCookiesForCall(context.Background(), "ego", "cookies.clear", rawJSON(t, params), t.Logf); err != nil || !handled {
		t.Fatalf("clear handled=%v err=%v", handled, err)
	}
	remaining := readStoredStorageOrigins(false)
	if !slices.Equal(remaining, []string{"https://other.test"}) {
		t.Fatalf("sidecar after site clear = %q, want only other-site origin", remaining)
	}
}

func TestRemoteCookiesClearAllRemovesStoredOrigins(t *testing.T) {
	var cleared []string
	fake := clearOriginsFakeCDP(t, &cleared)
	h := hostsWithFakeCDP(t, fake)
	path, _ := remoteStorageOriginsFile(false)
	appendStoredStorageOrigin(false, "https://app.example.com")
	params := proto.BrowserCookiesParams{Profile: proto.BrowserCookieProfileRemoteStrict, All: true, IncludeStorage: true}
	if _, handled, err := h.RemoteCookiesForCall(context.Background(), "ego", "cookies.clear", rawJSON(t, params), t.Logf); err != nil || !handled {
		t.Fatalf("clear all handled=%v err=%v", handled, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("sidecar should be removed after all=true clear, stat err=%v", err)
	}
	if got := readStoredStorageOrigins(false); got != nil {
		t.Fatalf("sidecar read after removal = %q, want nil", got)
	}
}

func TestRemoteCookiesClearFailedOriginIsNotPruned(t *testing.T) {
	handler := func(req fakeCDPRequest) fakeCDPResult {
		switch req.Method {
		case "Storage.getCookies":
			return fakeCDPResult{Result: map[string]any{"cookies": []any{}}}
		case "Storage.clearDataForOrigin":
			origin, _ := req.Params["origin"].(string)
			if origin == "https://zzz.example.com" {
				return fakeCDPResult{Error: 1}
			}
			return fakeCDPResult{Result: map[string]any{}}
		case "Target.createTarget":
			return fakeCDPResult{Result: map[string]any{"targetId": "tab-1"}}
		case "Target.attachToTarget":
			return fakeCDPResult{Result: map[string]any{"sessionId": "tab-session"}}
		case "Target.closeTarget":
			return fakeCDPResult{Result: map[string]any{}}
		}
		return fakeCDPResult{Result: map[string]any{}}
	}
	fake := newFakeCDP(t, handler)
	h := hostsWithFakeCDP(t, fake)
	appendStoredStorageOrigin(false, "https://app.example.com")
	appendStoredStorageOrigin(false, "https://zzz.example.com")
	params := proto.BrowserCookiesParams{Profile: proto.BrowserCookieProfileRemoteStrict, Sites: []string{"example.com"}, IncludeStorage: true}
	if _, handled, err := h.RemoteCookiesForCall(context.Background(), "ego", "cookies.clear", rawJSON(t, params), t.Logf); err == nil || !handled {
		t.Fatalf("expected clear error after failed origin, handled=%v err=%v", handled, err)
	}
	remaining := readStoredStorageOrigins(false)
	if !slices.Equal(remaining, []string{"https://zzz.example.com"}) {
		t.Fatalf("failed origin must remain; sidecar = %q", remaining)
	}
}

// TestRemoteStorageStateIPv6LoopbackImportAndClear verifies the [::1] localStorage origin is imported with its exact
// port, recorded in the sidecar, and cleared end-to-end with site "::1".
func TestRemoteStorageStateIPv6LoopbackImportAndClear(t *testing.T) {
	origin := "http://[::1]:3000"
	handler := func(req fakeCDPRequest) fakeCDPResult {
		switch req.Method {
		case "Target.createTarget":
			return fakeCDPResult{Result: map[string]any{"targetId": "target-1"}}
		case "Target.attachToTarget":
			return fakeCDPResult{Result: map[string]any{"sessionId": "session-1"}}
		case "Page.enable", "DOMStorage.enable", "Fetch.enable", "DOMStorage.setDOMStorageItem":
			return fakeCDPResult{Result: map[string]any{}}
		case "Page.navigate":
			return fakeCDPResult{
				Result: map[string]any{"frameId": "frame-1"},
				Events: []fakeCDPEvent{{
					Session: "session-1", Method: "Fetch.requestPaused",
					Params: map[string]any{"requestId": "req-1", "resourceType": "Document", "request": map[string]any{"url": origin + "/"}},
				}},
			}
		case "Fetch.fulfillRequest":
			return fakeCDPResult{Result: map[string]any{}, Events: []fakeCDPEvent{{Session: "session-1", Method: "Page.loadEventFired", Params: map[string]any{}}}}
		case "Fetch.failRequest", "Target.closeTarget":
			return fakeCDPResult{Result: map[string]any{}}
		case "Storage.getCookies":
			return fakeCDPResult{Result: map[string]any{"cookies": []any{}}}
		case "Storage.clearDataForOrigin":
			return fakeCDPResult{Result: map[string]any{}}
		}
		return fakeCDPResult{Result: map[string]any{}}
	}
	fake := newFakeCDP(t, handler)
	h := hostsWithFakeCDP(t, fake)
	importParams := proto.BrowserStorageStateImportParams{
		Profile: proto.BrowserCookieProfileRemoteStrict,
		Sites:   []string{"::1"},
		Origins: []browsercookieswire.StorageStateOrigin{{
			Origin:       origin,
			LocalStorage: []browsercookieswire.StorageStateItem{{Name: "token", Value: "v"}},
		}},
	}
	if _, handled, err := h.RemoteCookiesForCall(context.Background(), "ego", "storage_state.import", rawJSON(t, importParams), t.Logf); err != nil || !handled {
		t.Fatalf("ipv6 import handled=%v err=%v", handled, err)
	}
	if got := readStoredStorageOrigins(false); !slices.Contains(got, origin) {
		t.Fatalf("sidecar after ipv6 import = %q, want %q", got, origin)
	}

	clearParams := proto.BrowserCookiesParams{Profile: proto.BrowserCookieProfileRemoteStrict, Sites: []string{"::1"}, IncludeStorage: true}
	if _, handled, err := h.RemoteCookiesForCall(context.Background(), "ego", "cookies.clear", rawJSON(t, clearParams), t.Logf); err != nil || !handled {
		t.Fatalf("ipv6 clear handled=%v err=%v", handled, err)
	}
	var cleared []string
	for _, c := range fake.recorded() {
		if c.Method == "Storage.clearDataForOrigin" {
			if o, ok := c.Params["origin"].(string); ok {
				cleared = append(cleared, o)
			}
		}
	}
	if !slices.Contains(cleared, origin) {
		t.Fatalf("clearDataForOrigin calls = %q, missing %q", cleared, origin)
	}
	if got := readStoredStorageOrigins(false); len(got) != 0 {
		t.Fatalf("sidecar not pruned after ipv6 clear: %q", got)
	}
}
