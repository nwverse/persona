package browserprofiles

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/browsercookieswire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

type routeCall struct {
	method string
	params map[string]any
}

type fakeTarget struct {
	id       string
	caps     map[string]bool
	online   bool
	calls    []routeCall
	callFail error
}

func (t *fakeTarget) ID() string { return t.id }

func (t *fakeTarget) HasCapability(capability string) bool { return t.caps[capability] }

func (t *fakeTarget) IsOnline() bool { return t.online }

func (t *fakeTarget) CallBuiltin(_ context.Context, method string, params, out any) error {
	if t.callFail != nil {
		return t.callFail
	}
	m, _ := params.(map[string]any)
	t.calls = append(t.calls, routeCall{method: method, params: m})
	switch method {
	case "browser.storage_state.import":
		profile, _ := m["profile"].(string)
		res := proto.BrowserStorageStateImportResult{
			Sites:   []proto.BrowserCookieSite{{Domain: "example.com", Count: 1}},
			Profile: proto.BrowserCookieProfile(profile),
		}
		if cs, ok := m["cookies"].([]proto.BrowserCookie); ok {
			res.ImportedCookies = len(cs)
		}
		if origins, ok := m["origins"].([]browsercookieswire.StorageStateOrigin); ok {
			res.ImportedOrigins = len(origins)
			for _, o := range origins {
				res.ImportedStorageKeys += len(o.LocalStorage)
			}
		}
		*out.(*proto.BrowserStorageStateImportResult) = res
	case "browser.cookies.list", "browser.cookies.import":
		*out.(*proto.BrowserCookies) = proto.BrowserCookies{Sites: []proto.BrowserCookieSite{{Domain: "example.com", Count: 1}}}
	case "browser.cookies.clear":
		res := proto.BrowserCookies{Removed: 1, Sites: []proto.BrowserCookieSite{}}
		if m["include_storage"] == true {
			res.ClearedOrigins = 3
		}
		*out.(*proto.BrowserCookies) = res
	}
	return nil
}

func newTarget(caps ...string) *fakeTarget {
	m := map[string]bool{}
	for _, c := range caps {
		m[c] = true
	}
	return &fakeTarget{id: "mac", caps: m, online: true}
}

func remoteTarget() *fakeTarget {
	return newTarget(nodeproto.RemoteBrowserCookiesV1, nodeproto.RemoteBrowserStorageStateV1)
}

func logfTo(log *bytes.Buffer) func(string, ...any) {
	if log == nil {
		return nil
	}
	return func(format string, args ...any) { fmt.Fprintf(log, format+"\n", args...) }
}

func decodeOut(w *httptest.ResponseRecorder) map[string]any {
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return out
}

func doStorageState(t *testing.T, target *fakeTarget, profile, body string, own bool, actor string, log *bytes.Buffer) (int, map[string]any) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/api/v1/machines/mac/browser/profiles/"+profile+"/storage-state", strings.NewReader(body))
	r.SetPathValue("profile", profile)
	w := httptest.NewRecorder()
	ServeStorageState(w, r, target, own, actor, logfTo(log))
	return w.Code, decodeOut(w)
}

func doProfileCookies(t *testing.T, target *fakeTarget, method, profile, query, body string, own bool, actor string, log *bytes.Buffer) (int, map[string]any) {
	t.Helper()
	path := "/api/v1/machines/mac/browser/profiles/" + profile + "/cookies"
	if query != "" {
		path += "?" + query
	}
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.SetPathValue("profile", profile)
	w := httptest.NewRecorder()
	ServeProfileCookies(w, r, target, own, actor, func() bool { return true }, logfTo(log))
	return w.Code, decodeOut(w)
}

func doLegacyCookies(t *testing.T, target *fakeTarget, method, query, body string, own bool, actor string, log *bytes.Buffer) (int, map[string]any) {
	t.Helper()
	path := "/api/v1/machines/mac/browser/cookies"
	if query != "" {
		path += "?" + query
	}
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	w := httptest.NewRecorder()
	ServeCookies(w, r, target, own, actor, func() bool { return true }, logfTo(log))
	return w.Code, decodeOut(w)
}

func TestServeStorageStateLoopbackCookie(t *testing.T) {
	target := remoteTarget()
	var logged bytes.Buffer
	body := `{"sites":["localhost"],"cookies":[{"name":"sid","value":"local-cookie-s3cr3t","domain":"localhost"}],"origins":[{"origin":"http://localhost:3000","localStorage":[{"name":"token","value":"local-ls-s3cr3t"}]}]}`
	code, out := doStorageState(t, target, "remote_strict", body, true, "iPhone", &logged)
	if code != http.StatusOK || out["imported_cookies"] != 1.0 || out["imported_origins"] != 1.0 || out["imported_storage_keys"] != 1.0 {
		t.Fatalf("loopback storage state import: %d %v", code, out)
	}
	blob, _ := json.Marshal(out)
	if strings.Contains(string(blob), "s3cr3t") || strings.Contains(logged.String(), "s3cr3t") {
		t.Fatalf("loopback import leaked value: response=%s log=%s", blob, logged.String())
	}
	if len(target.calls) != 1 || target.calls[0].method != "browser.storage_state.import" {
		t.Fatalf("node storage state calls = %+v", target.calls)
	}
}

func TestServeStorageState(t *testing.T) {
	target := remoteTarget()
	var logged bytes.Buffer
	own := true
	const actor = "iPhone"

	// Only the user's own signed-in apps may import storage state or clear site storage.
	if code, _ := doStorageState(t, target, "remote_strict", `{"sites":["example.com"],"cookies":[{"name":"a","value":"v","domain":"example.com"}]}`, !own, actor, &logged); code != http.StatusForbidden {
		t.Fatalf("non-owner storage state: %d, want 403", code)
	}
	if code, _ := doProfileCookies(t, target, http.MethodDelete, "remote_strict", "site=example.com&include_storage=1", "", !own, actor, &logged); code != http.StatusForbidden {
		t.Fatalf("non-owner clear include_storage: %d, want 403", code)
	}
	if code, _ := doLegacyCookies(t, target, http.MethodDelete, "all=1&include_storage=1", "", !own, actor, &logged); code != http.StatusForbidden {
		t.Fatalf("non-owner legacy clear: %d, want 403", code)
	}

	do := func(profile, body string) (int, map[string]any) {
		return doStorageState(t, target, profile, body, own, actor, &logged)
	}
	for _, badProfile := range []string{"assistant", "bogus"} {
		if code, _ := do(badProfile, `{"sites":["example.com"]}`); code != http.StatusBadRequest {
			t.Fatalf("profile path %s: %d, want 400", badProfile, code)
		}
	}
	valid := `{"sites":["example.com"],"cookies":[{"name":"sid","value":"cookie-s3cr3t","domain":".example.com"}],"origins":[{"origin":"https://app.example.com","localStorage":[{"name":"token","value":"ls-s3cr3t"}]}]}`
	for _, bad := range []string{
		`{"sites":["example.com"],"cookies":[{"name":"sid","value":"secret-cookie","domain":"example.org"}]}`,
		`{"sites":["example.com"],"origins":[{"origin":"https://example.org","localStorage":[]}]}`,
		`{"sites":["example.com"],"origins":[{"origin":"http://example.com","localStorage":[]}]}`,
		`{"sites":["example.com"],"origins":[{"origin":"https://user@example.com","localStorage":[]}]}`,
		`{"sites":["example.com"],"origins":[{"origin":"https://example.com/path","localStorage":[]}]}`,
		`{"sites":["example.com"],"origins":[{"origin":"https://example.com?q=1","localStorage":[]}]}`,
		`{"sites":["example.com"],"origins":[{"origin":"https://example.com#f","localStorage":[]}]}`,
		`{"sites":[],"origins":[{"origin":"https://example.com","localStorage":[]}]}`,
		`{"sites":["example.com"]}`,
	} {
		code, out := do("remote_strict", bad)
		if code != http.StatusBadRequest {
			t.Fatalf("invalid payload %s: %d %v, want 400", bad, code, out)
		}
		blob, _ := json.Marshal(out)
		if strings.Contains(string(blob), "secret-cookie") {
			t.Fatalf("error response leaked cookie value: %s", blob)
		}
	}
	tooManyOrigins := make([]map[string]any, 21)
	for i := range tooManyOrigins {
		tooManyOrigins[i] = map[string]any{"origin": "https://o" + string(rune('a'+i)) + ".example.com", "localStorage": []any{}}
	}
	raw, _ := json.Marshal(map[string]any{"sites": []string{"example.com"}, "origins": tooManyOrigins})
	if code, _ := do("remote_strict", string(raw)); code != http.StatusBadRequest {
		t.Fatalf("21 origins: %d, want 400", code)
	}
	items := make([]map[string]any, 501)
	for i := range items {
		items[i] = map[string]any{"name": "k", "value": "v"}
	}
	raw, _ = json.Marshal(map[string]any{"sites": []string{"example.com"}, "origins": []any{map[string]any{"origin": "https://example.com", "localStorage": items}}})
	if code, _ := do("remote_strict", string(raw)); code != http.StatusBadRequest {
		t.Fatalf("501 localStorage keys: %d, want 400", code)
	}
	raw, _ = json.Marshal(map[string]any{"sites": []string{"example.com"}, "origins": []any{map[string]any{
		"origin":       "https://example.com",
		"localStorage": []any{map[string]any{"name": "big", "value": strings.Repeat("x", 1<<20)}},
	}}})
	if code, _ := do("remote_strict", string(raw)); code != http.StatusBadRequest {
		t.Fatalf("oversized localStorage origin: %d, want 400", code)
	}
	body := `{"sites":["example.com"],"origins":[{"origin":"https://example.com","localStorage":[{"name":"k","value":"` + strings.Repeat("x", (8<<20)+1024) + `"}]}]}`
	if code, _ := do("remote_strict", body); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body: %d, want 413", code)
	}

	code, out := do("remote_strict", valid)
	if code != http.StatusOK || out["imported_cookies"] != 1.0 || out["imported_origins"] != 1.0 || out["imported_storage_keys"] != 1.0 || out["profile"] != "remote_strict" {
		t.Fatalf("storage state import: %d %v", code, out)
	}
	if len(target.calls) != 1 {
		t.Fatalf("node calls = %+v", target.calls)
	}
	call := target.calls[0]
	if call.method != "browser.storage_state.import" || call.params["profile"] != "remote_strict" {
		t.Fatalf("node storage state call = %+v", call)
	}
	if sites, ok := call.params["sites"].([]string); !ok || len(sites) != 1 || sites[0] != "example.com" {
		t.Fatalf("node sites = %v", call.params["sites"])
	}
	if cs, ok := call.params["cookies"].([]proto.BrowserCookie); !ok || len(cs) != 1 || cs[0].Value != "cookie-s3cr3t" {
		t.Fatalf("node cookies = %v", call.params["cookies"])
	}
	if origins, ok := call.params["origins"].([]browsercookieswire.StorageStateOrigin); !ok || len(origins) != 1 {
		t.Fatalf("node origins = %v", call.params["origins"])
	} else if origins[0].Origin != "https://app.example.com" || len(origins[0].LocalStorage) != 1 || origins[0].LocalStorage[0].Value != "ls-s3cr3t" {
		t.Fatalf("node origin payload = %+v", origins[0])
	}
	blob, _ := json.Marshal(out)
	if strings.Contains(string(blob), "s3cr3t") {
		t.Fatalf("response leaked secret: %s", blob)
	}
	if log := logged.String(); strings.Contains(log, "s3cr3t") || strings.Contains(log, "token") ||
		!strings.Contains(log, "browser storage state import profile=remote_strict: cookies 1, origins 1, keys 1, sites example.com") || !strings.Contains(log, "[mac]") {
		t.Fatalf("audit log = %s", log)
	}

	// Clearing with include_storage forwards the flag and logs value-free counts.
	target.calls = nil
	logged.Reset()
	code, out = doProfileCookies(t, target, http.MethodDelete, "remote_strict", "site=example.com&include_storage=1", "", own, actor, &logged)
	if code != http.StatusOK || out["removed"] != 1.0 || out["cleared_origins"] != 3.0 || out["profile"] != "remote_strict" {
		t.Fatalf("clear include_storage: %d %v", code, out)
	}
	if len(target.calls) != 1 {
		t.Fatalf("node clear calls = %+v", target.calls)
	}
	clearCall := target.calls[0]
	if clearCall.method != "browser.cookies.clear" || clearCall.params["include_storage"] != true || clearCall.params["profile"] != "remote_strict" {
		t.Fatalf("node clear call = %+v", clearCall)
	}
	if log := logged.String(); !strings.Contains(log, "cleared origins 3") || !strings.Contains(log, "with storage") {
		t.Fatalf("clear audit log = %s", log)
	}

	// The legacy route must never accept include_storage; the old paths stay cookie-only.
	for _, legacy := range []string{"all=1&include_storage=1", "site=example.com&include_storage=1"} {
		if code, _ := doLegacyCookies(t, target, http.MethodDelete, legacy, "", own, actor, &logged); code != http.StatusBadRequest {
			t.Fatalf("legacy %s: %d, want 400", legacy, code)
		}
	}
	if code, _ := doProfileCookies(t, target, http.MethodDelete, "remote_strict", "site=example.com&include_storage=2", "", own, actor, &logged); code != http.StatusBadRequest {
		t.Fatalf("bad include_storage value: %d, want 400", code)
	}
	if code, _ := doProfileCookies(t, target, http.MethodPost, "remote_strict", "include_storage=1", `{"cookies":[{"name":"a","value":"v","domain":"example.com"}]}`, own, actor, &logged); code != http.StatusBadRequest {
		t.Fatalf("include_storage on import: %d, want 400", code)
	}
	target.calls = nil
	code, out = doProfileCookies(t, target, http.MethodDelete, "remote_strict", "site=example.com", "", own, actor, &logged)
	if code != http.StatusOK || out["cleared_origins"] != nil {
		t.Fatalf("cookie-only clear changed: %d %v", code, out)
	}
	if len(target.calls) != 1 || target.calls[0].params["include_storage"] == true {
		t.Fatalf("cookie-only clear calls = %+v", target.calls)
	}

	// N-1: a node with cookies capability but no storage-state capability fails closed and is never called.
	old := newTarget(nodeproto.RemoteBrowserCookiesV1)
	if code, out := doStorageState(t, old, "remote_strict", valid, own, actor, &logged); code != http.StatusConflict || out["error"] == "" {
		t.Fatalf("old node storage-state: %d %v, want 409", code, out)
	}
	if code, out := doProfileCookies(t, old, http.MethodDelete, "remote_strict", "site=example.com&include_storage=1", "", own, actor, &logged); code != http.StatusConflict || out["error"] == "" {
		t.Fatalf("old node include_storage clear: %d %v, want 409", code, out)
	}
	if len(old.calls) != 0 {
		t.Fatalf("old node received storage-state call: %+v", old.calls)
	}
	if code, out := doProfileCookies(t, old, http.MethodDelete, "remote_strict", "site=example.com", "", own, actor, &logged); code != http.StatusOK || out["removed"] != 1.0 {
		t.Fatalf("old node cookie-only clear: %d %v", code, out)
	}
	// Even a node that has storage capability but lacks the cookies capability cannot be used by the remote route.
	noCookies := newTarget(nodeproto.RemoteBrowserStorageStateV1)
	if code, _ := doProfileCookies(t, noCookies, http.MethodDelete, "remote_strict", "site=example.com&include_storage=1", "", own, actor, &logged); code != http.StatusConflict {
		t.Fatalf("no cookies capability clear include_storage: %d, want 409", code)
	}
	target.online = false
	if code, _ := doStorageState(t, target, "remote_strict", valid, own, actor, &logged); code != http.StatusConflict {
		t.Fatalf("offline storage-state: %d, want 409", code)
	}
	if code, _ := doProfileCookies(t, target, http.MethodDelete, "remote_strict", "site=example.com&include_storage=1", "", own, actor, &logged); code != http.StatusConflict {
		t.Fatalf("offline include_storage clear: %d, want 409", code)
	}
}
