package extmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func cookieHTTP(t *testing.T, h *Manager, mid, method, query, body string, p *principal) (int, map[string]any) {
	path := "/api/v1/machines/" + mid + "/browser/cookies" + query
	if strings.HasSuffix(method, " sync") {
		method, path = http.MethodPost, "/api/v1/machines/"+mid+"/browser/cookies/sync"
	}
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.SetPathValue("mid", mid)
	if p != nil {
		req = req.WithContext(context.WithValue(req.Context(), principalKey{}, *p))
	}
	rec := httptest.NewRecorder()
	if strings.HasSuffix(req.URL.Path, "/sync") {
		h.syncBrowserCookies(rec, req, h.localMachine(mid))
	} else {
		h.browserCookies(rec, req, h.localMachine(mid))
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}
func cookieNode(t *testing.T, h *Manager, id string, export []proto.BrowserCookie) (*Machine, func() []browserCallSeen) {
	if export == nil {
		export = []proto.BrowserCookie{{Name: "sid", Value: "remote-s3cr3t-value", Domain: ".example.com", Path: "/", Secure: true}}
	}
	return fakeBrowserNode(t, h, id, "darwin", func(method string, _ json.RawMessage, p map[string]any) (any, error) {
		cs, _ := p["cookies"].([]any)
		switch method {
		case "browser.cookies.list", "browser.cookies.import":
			return proto.BrowserCookies{Sites: []proto.BrowserCookieSite{{Domain: "example.com", Count: 1}}, Imported: len(cs)}, nil
		case "browser.cookies.clear":
			return proto.BrowserCookies{Removed: 1}, nil
		case "browser.cookies.export":
			return proto.BrowserCookieExport{Cookies: export}, nil
		}
		return nil, nil
	})
}
func withoutRemoteCookieCapability(m *Machine) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.info.Capabilities = slices.DeleteFunc(slices.Clone(m.info.Capabilities), func(c string) bool { return c == nodeproto.RemoteBrowserCookiesV1 })
}
func importedValue(seen func() []browserCallSeen, value string) bool {
	for _, c := range seen() {
		if cs, _ := c.Params["cookies"].([]any); c.Method == "browser.cookies.import" && len(cs) == 1 && cs[0].(map[string]any)["value"] == value {
			return true
		}
	}
	return false
}
func assertNoSecretInHub(t *testing.T, h *Manager, store *extensionStore, secret string) {
	store.mu.Lock()
	blob, _ := json.Marshal([]any{store.rows, store.secrets})
	store.mu.Unlock()
	if bytes.Contains(blob, []byte(secret)) {
		t.Fatal("hub store persisted cookie value")
	}
	for _, a := range store.audits() {
		if strings.Contains(a.plugin+a.action+a.actor+string(a.detail), secret) {
			t.Fatal("hub audit persisted cookie value")
		}
	}
	_ = filepath.Walk(h.cfg.dir, func(path string, info os.FileInfo, err error) error {
		if err == nil && info != nil && !info.IsDir() {
			if b, _ := os.ReadFile(path); bytes.Contains(b, []byte(secret)) {
				t.Fatalf("hub data file %s persisted cookie value", path)
			}
		}
		return nil
	})
}
func TestBrowserCookies(t *testing.T) {
	h, store := extensionTestHub(t)
	mac, seen := egoMac(t, h, "mac")
	var logged bytes.Buffer
	logTo(h, &logged)
	own := &principal{ID: "dev_phone", Name: "iPhone", Role: roleFull}
	do := func(method, query, body string, p *principal) (int, map[string]any) {
		return cookieHTTP(t, h, "mac", method, query, body, p)
	}
	if code, _ := do("GET", "", "", own); code != 404 {
		t.Fatalf("plugin off: %d", code)
	}
	if code, out := do("GET", "?profile=remote_strict", "", own); code != 200 || out["profile"] != "remote_strict" {
		t.Fatalf("remote profile with extension off: %d %v", code, out)
	}
	for _, bad := range []struct{ method, query, body string }{
		{"GET", "?profile=bogus", ""}, {"POST", "", `{"profile":"bogus","cookies":[{"name":"a","value":"v","domain":"example.com"}]}`}, {"POST", "?profile=remote_strict", `{"profile":"remote_private_allowed","cookies":[]}`},
	} {
		if code, _ := do(bad.method, bad.query, bad.body, own); code != 400 {
			t.Fatalf("invalid profile %+v: %d", bad, code)
		}
	}
	if err := h.extensions.reg.SetEnabled(context.Background(), egoExtensionID, true, "test"); err != nil {
		t.Fatal(err)
	}
	if err := h.extensions.reg.SetConfig(context.Background(), egoExtensionID, json.RawMessage(`{"machines":["mac"]}`), "test"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		p    *principal
	}{
		{"no principal", nil}, {"pairing", &principal{Role: roleFull}}, {"paired full", &principal{ID: "dev_cli", Name: "cli", Role: roleFull, Paired: true}},
		{"assistant/mcp", &principal{ID: "assistant", Name: "assistant", Role: roleAnswer}}, {"guest", &principal{ID: "guest", Name: "guest", Role: "guest"}},
		{"extension", &principal{ID: "ext_1", Name: "ext", Role: roleExtension, Extension: "demo"}},
	} {
		for _, method := range []string{"GET", "POST", "DELETE"} {
			if code, _ := do(method, "?all=1&profile=remote_strict", `{"profile":"remote_strict","cookies":[{"name":"a","value":"v","domain":"example.com"}]}`, tc.p); code != 403 {
				t.Fatalf("%s by %s: %d, want 403", method, tc.name, code)
			}
		}
	}
	if code, out := do("GET", "", "", own); code != 200 || len(out["sites"].([]any)) != 1 {
		t.Fatalf("list: %d %v", code, out)
	}
	body := `{"cookies":[{"name":"sid","value":"s3cr3t-value","domain":".example.com","secure":true},{"name":"b","value":"v2","domain":"shop.example.org"}]}`
	if code, out := do("POST", "", body, own); code != 200 || out["imported"] != 2.0 {
		t.Fatalf("import: %d %v", code, out)
	}
	if code, out := do("DELETE", "?all=1", "", own); code != 200 || out["removed"] != 2.0 || out["sites"] == nil {
		t.Fatalf("clear: %d %v", code, out)
	}
	if code, _ := do("DELETE", "", "", own); code != 400 {
		t.Fatalf("clear nothing: %d", code)
	}
	if code, _ := do("POST", "", `{"cookies":[]}`, own); code != 400 {
		t.Fatalf("import nothing: %d", code)
	}
	if code, out := do("POST", "?profile=remote_private_allowed", `{"cookies":[{"name":"rsid","value":"remote-s3cr3t","domain":".example.com"}]}`, own); code != 200 || out["profile"] != "remote_private_allowed" {
		t.Fatalf("remote import: %d %v", code, out)
	}
	var imported []any
	remoteImport := false
	for _, c := range seen() {
		if c.Method != "browser.cookies.import" {
			continue
		}
		if c.Params["profile"] == "remote_private_allowed" {
			remoteImport = true
		} else {
			imported = c.Params["cookies"].([]any)
		}
	}
	if len(imported) != 2 || imported[0].(map[string]any)["value"] != "s3cr3t-value" || !remoteImport {
		t.Fatalf("node import calls: %v remote=%v", imported, remoteImport)
	}
	if strings.Contains(logged.String(), "s3cr3t") || !strings.Contains(logged.String(), "import 2 for example.com,shop.example.org by iPhone") || !strings.Contains(logged.String(), "profile=remote_private_allowed") {
		t.Fatalf("log: %s", logged.String())
	}
	assertNoSecretInHub(t, h, store, "remote-s3cr3t")
	old, oldSeen := cookieNode(t, h, "old", nil)
	withoutRemoteCookieCapability(old)
	if code, out := cookieHTTP(t, h, "old", "GET", "?profile=remote_strict", "", own); code != 409 || out["error"] == "" {
		t.Fatalf("old node remote profile: %d %v", code, out)
	}
	for _, c := range oldSeen() {
		if p, ok := c.Params["profile"].(string); ok && p != "" {
			t.Fatalf("old node received profile %q", p)
		}
	}
	mac.mu.Lock()
	mac.online = false
	mac.mu.Unlock()
	if code, _ := do("GET", "", "", own); code != 409 {
		t.Fatalf("offline: %d", code)
	}
}
func TestBrowserCookiesCrossProfileSync(t *testing.T) {
	h, store := extensionTestHub(t)
	var logged bytes.Buffer
	logTo(h, &logged)
	own := &principal{ID: "dev_phone", Name: "iPhone", Role: roleFull}
	_, macSeen := egoMacWithCalls(t, h, "mac", func(method string, params json.RawMessage) (any, error) {
		if method == "browser.cookies.export" {
			return proto.BrowserCookieExport{Cookies: []proto.BrowserCookie{{Name: "sid", Value: "sync-s3cr3t-value", Domain: ".example.com", Path: "/", Secure: true}}}, nil
		}
		return nil, nil
	})
	_, linuxSeen := cookieNode(t, h, "linux", []proto.BrowserCookie{{Name: "lsid", Value: "linux-s3cr3t-value", Domain: ".example.com", Path: "/", Secure: true}})
	if err := h.extensions.reg.SetEnabled(context.Background(), egoExtensionID, true, "test"); err != nil {
		t.Fatal(err)
	}
	if err := h.extensions.reg.SetConfig(context.Background(), egoExtensionID, json.RawMessage(`{"machines":["mac"]}`), "test"); err != nil {
		t.Fatal(err)
	}
	syncDo := func(mid, body string, p *principal) (int, map[string]any) {
		return cookieHTTP(t, h, mid, "POST sync", "", body, p)
	}
	for _, tc := range []struct {
		mid, body string
		want      int
	}{
		{"mac", `{"source_machine_id":"mac","target_profile":"remote_strict","sites":["example.com"]}`, 200}, {"mac", `{"source_machine_id":"mac","sites":["example.com"]}`, 400},
		{"linux", `{"source_machine_id":"mac","target_profile":"remote_private_allowed","sites":["example.com"]}`, 200}, {"mac", `{"source_machine_id":"linux","source_profile":"remote_strict","sites":["example.com"]}`, 200},
	} {
		code, out := syncDo(tc.mid, tc.body, own)
		if code != tc.want || (tc.want == 200 && out["imported"] != 1.0) {
			t.Fatalf("sync %s: %d %v", tc.body, code, out)
		}
	}
	var sawExport, sawImport, sawMacImport bool
	for _, c := range append(linuxSeen(), macSeen()...) {
		switch {
		case c.Method == "browser.cookies.export" && c.Params["profile"] == "remote_strict":
			sawExport = true
		case c.Method == "browser.cookies.import" && c.Params["profile"] == "remote_private_allowed":
			sawImport = true
		case c.Method == "browser.cookies.import" && c.Params["profile"] == "remote_strict":
			sawMacImport = true
		}
	}
	if !sawImport || !sawExport || !sawMacImport {
		t.Fatalf("profiles not forwarded: import=%v export=%v macImport=%v", sawImport, sawExport, sawMacImport)
	}
	if strings.Contains(logged.String(), "s3cr3t") ||
		!strings.Contains(logged.String(), "profiles=assistant->remote_strict") ||
		!strings.Contains(logged.String(), "profiles=assistant->remote_private_allowed") ||
		!strings.Contains(logged.String(), "profiles=remote_strict->assistant") {
		t.Fatalf("sync log: %s", logged.String())
	}
	assertNoSecretInHub(t, h, store, "sync-s3cr3t-value")
	assertNoSecretInHub(t, h, store, "linux-s3cr3t-value")
	for _, tc := range []struct {
		name string
		p    *principal
	}{
		{"no principal", nil}, {"assistant/mcp", &principal{ID: "assistant", Role: roleAnswer}}, {"guest", &principal{ID: "guest", Role: "guest"}}, {"extension", &principal{ID: "ext_1", Role: roleExtension, Extension: "demo"}},
	} {
		if code, _ := syncDo("linux", `{"source_machine_id":"mac","target_profile":"remote_strict","sites":["example.com"]}`, tc.p); code != 403 {
			t.Fatalf("sync by %s: %d, want 403", tc.name, code)
		}
	}
	for _, body := range []string{
		`{"source_machine_id":"mac","source_profile":"bogus","sites":["example.com"]}`, `{"source_machine_id":"mac","target_profile":"bogus","sites":["example.com"]}`,
	} {
		if code, _ := syncDo("linux", body, own); code != 400 {
			t.Fatalf("invalid profile sync %s: %d, want 400", body, code)
		}
	}
	old, oldSeen := cookieNode(t, h, "old", nil)
	withoutRemoteCookieCapability(old)
	if code, _ := syncDo("old", `{"source_machine_id":"mac","target_profile":"remote_strict","sites":["example.com"]}`, own); code != 409 {
		t.Fatalf("old target remote profile: %d, want 409", code)
	}
	if code, _ := syncDo("linux", `{"source_machine_id":"old","source_profile":"remote_strict","target_profile":"remote_private_allowed","sites":["example.com"]}`, own); code != 409 {
		t.Fatalf("old source remote profile: %d, want 409", code)
	}
	for _, c := range oldSeen() {
		if p, ok := c.Params["profile"].(string); ok && p != "" {
			t.Fatalf("old node received profile %q", p)
		}
	}
}
