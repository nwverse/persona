package hub

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestURLSignRoundTripAndScoping(t *testing.T) {
	store := newReadOnlyTestStore()
	h := newTestHub(t)
	h.store = store
	devToken := "jd_urlsign_device_token_1234567890"
	devID := "dev_urlsign1"
	if err := store.CreateDeviceToken(context.Background(), db.DeviceToken{
		ID: devID, Name: "Browser", Kind: "web", Role: roleFull,
	}, hashToken(devToken)); err != nil {
		t.Fatal(err)
	}
	routes := h.routes()

	sign := func(bearer string, urls []string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{"urls": urls})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/url-sign", bytes.NewReader(body))
		req.RemoteAddr = "127.0.0.1:41001"
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec
	}

	target := "/api/v1/machines?a=1&b=hello+world"
	rec := sign(devToken, []string{target, "/api/v1/sessions"})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/auth/url-sign: got %d %s", rec.Code, rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", cc)
	}
	var resp struct {
		URLs      []string `json:"urls"`
		ExpiresAt string   `json:"expires_at"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp.URLs) != 2 || resp.ExpiresAt == "" {
		t.Fatalf("unexpected response: %+v", resp)
	}
	signedTarget := resp.URLs[0]
	if strings.Contains(signedTarget, devToken) || strings.Contains(signedTarget, "token=") {
		t.Fatalf("signed URL must not contain device token: %s", signedTarget)
	}
	if !strings.Contains(signedTarget, "&sig=v1.") {
		t.Fatalf("signed URL missing v1 sig: %s", signedTarget)
	}

	// GET with signed URL succeeds without Authorization header.
	getReq := httptest.NewRequest(http.MethodGet, signedTarget, nil)
	getReq.RemoteAddr = "127.0.0.1:41001"
	getRec := httptest.NewRecorder()
	routes.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET signed URL: got %d %s", getRec.Code, getRec.Body.String())
	}

	// HEAD with signed URL also succeeds.
	headReq := httptest.NewRequest(http.MethodHead, signedTarget, nil)
	headReq.RemoteAddr = "127.0.0.1:41001"
	headRec := httptest.NewRecorder()
	routes.ServeHTTP(headRec, headReq)
	if headRec.Code != http.StatusOK {
		t.Fatalf("HEAD signed URL: got %d %s", headRec.Code, headRec.Body.String())
	}

	// Tampering with path, query, or HTTP method must fail closed with 401.
	u, _ := url.Parse(signedTarget)
	sig := u.Query().Get("sig")
	tampered := []struct {
		name   string
		method string
		url    string
	}{
		{"wrong_path", http.MethodGet, "/api/v1/sessions?sig=" + url.QueryEscape(sig)},
		{"added_query", http.MethodGet, signedTarget + "&extra=1"},
		{"changed_query", http.MethodGet, strings.Replace(signedTarget, "a=1", "a=2", 1)},
		{"dropped_query", http.MethodGet, "/api/v1/machines?a=1&sig=" + url.QueryEscape(sig)},
		{"duplicate_sig", http.MethodGet, signedTarget + "&sig=" + url.QueryEscape(sig)},
		{"post_method", http.MethodPost, signedTarget},
		{"delete_method", http.MethodDelete, signedTarget},
		{"bad_sig", http.MethodGet, "/api/v1/machines?sig=v1.abc.def"},
		{"resign_attempt", http.MethodPost, "/api/v1/auth/url-sign?sig=" + url.QueryEscape(sig)},
	}
	for _, tc := range tampered {
		req := httptest.NewRequest(tc.method, tc.url, nil)
		req.RemoteAddr = "127.0.0.1:41001"
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s: got %d %s, want 401", tc.name, w.Code, w.Body.String())
		}
	}

	// Invalid inputs to POST /api/v1/auth/url-sign must return 400.
	badInputs := [][]string{
		{},
		{"https://example.com/api/v1/machines"},
		{"//example.com/api/v1/machines"},
		{"/machines"},
		{"/api/v1/auth/tokens"},
		{"/api/v1/admin/devices"},
		{"/api/v1/machines/../auth/tokens"},
		{"/api/v1/machines?token=abc"},
		{"/api/v1/machines?sig=abc"},
		{"/api/v1/machines#frag"},
	}
	for _, bad := range badInputs {
		w := sign(devToken, bad)
		if w.Code != http.StatusBadRequest {
			t.Errorf("sign(%v): got %d %s, want 400", bad, w.Code, w.Body.String())
		}
	}

	// Revoking the device immediately invalidates previously minted signed URLs.
	store.mu.Lock()
	store.revokedIDs[devID] = true
	store.mu.Unlock()
	h.revoked(devID)

	revokedReq := httptest.NewRequest(http.MethodGet, signedTarget, nil)
	revokedReq.RemoteAddr = "127.0.0.1:41001"
	revokedRec := httptest.NewRecorder()
	routes.ServeHTTP(revokedRec, revokedReq)
	if revokedRec.Code != http.StatusUnauthorized {
		t.Fatalf("GET signed URL after device revocation: got %d %s, want 401", revokedRec.Code, revokedRec.Body.String())
	}
}

func TestURLSignExpiryAndReadOnlyEnforcement(t *testing.T) {
	store := newReadOnlyTestStore()
	h := newTestHub(t)
	h.store = store
	h.cfg.Security.AllowReadOnlySessions = true
	routes := h.routes()

	// Expired signed URL fails with 401.
	expiredURL, _, err := h.signURLForPrincipal(principal{Role: roleFull}, "/api/v1/machines", time.Now().UTC().Add(-urlSignTTL-time.Minute))
	if err != nil {
		t.Fatalf("sign expired URL: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, expiredURL, nil)
	req.RemoteAddr = "127.0.0.1:41002"
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expired signed URL: got %d %s, want 401", rec.Code, rec.Body.String())
	}

	// Master-token signed URL is still rejected over public internet.
	masterSigned, _, err := h.signURLForPrincipal(principal{Role: roleFull}, "/api/v1/machines", time.Now().UTC())
	if err != nil {
		t.Fatalf("sign master URL: %v", err)
	}
	pubReq := httptest.NewRequest(http.MethodGet, masterSigned, nil)
	pubReq.RemoteAddr = "203.0.113.5:55555"
	pubRec := httptest.NewRecorder()
	routes.ServeHTTP(pubRec, pubReq)
	if pubRec.Code != http.StatusForbidden {
		t.Fatalf("master signed URL from public IP: got %d %s, want 403", pubRec.Code, pubRec.Body.String())
	}

	// Temporary view link (roleReadOnly) can sign allowed GET routes, cannot sign file/download.
	viewTok, _, err := h.mintViewLink(10 * time.Minute)
	if err != nil {
		t.Fatalf("mintViewLink: %v", err)
	}
	signAs := func(tok string, targets []string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{"urls": targets})
		r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/url-sign", bytes.NewReader(body))
		r.RemoteAddr = "127.0.0.1:41002"
		r.Header.Set("Authorization", "Bearer "+tok)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, r)
		return w
	}

	okSign := signAs(viewTok, []string{"/api/v1/machines"})
	if okSign.Code != http.StatusOK {
		t.Fatalf("view link sign allowed GET: got %d %s", okSign.Code, okSign.Body.String())
	}
	var okResp struct {
		URLs []string `json:"urls"`
	}
	if err := json.Unmarshal(okSign.Body.Bytes(), &okResp); err != nil || len(okResp.URLs) != 1 {
		t.Fatalf("decode okSign: %v %s", err, okSign.Body.String())
	}
	roGet := httptest.NewRequest(http.MethodGet, okResp.URLs[0], nil)
	roGet.RemoteAddr = "127.0.0.1:41002"
	roRec := httptest.NewRecorder()
	routes.ServeHTTP(roRec, roGet)
	if roRec.Code != http.StatusOK {
		t.Fatalf("GET view-link signed URL: got %d %s", roRec.Code, roRec.Body.String())
	}

	deniedSign := signAs(viewTok, []string{"/api/v1/machines/m1/file/download?path=%2Fetc%2Fhosts"})
	if deniedSign.Code != http.StatusForbidden {
		t.Fatalf("view link sign forbidden file/download: got %d %s, want 403", deniedSign.Code, deniedSign.Body.String())
	}
}

func TestRelayQueryStripsSigAndToken(t *testing.T) {
	got := relayQuery("path=%2Fa.png&token=secret&sig=v1.abc.def&inline=1")
	if got != "path=%2Fa.png&inline=1" {
		t.Fatalf("relayQuery = %q, want %q", got, "path=%2Fa.png&inline=1")
	}
}

func TestWSSubprotocolAuthDoesNotLeakTokenInURLOrResponse(t *testing.T) {
	store := newReadOnlyTestStore()
	h := newTestHub(t)
	h.store = store
	devToken := "jd_ws_subproto_test_token_abcdef"
	if err := store.CreateDeviceToken(context.Background(), db.DeviceToken{
		ID: "dev_ws1", Name: "Web", Kind: "web", Role: roleFull,
	}, hashToken(devToken)); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h.routes())
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/v1/ws?features=sessions_list"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	authProto := wsAuthTokenPrefix + base64.RawURLEncoding.EncodeToString([]byte(devToken))
	conn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		Subprotocols: []string{wsAuthSubprotocol, authProto},
	})
	if err != nil {
		t.Fatalf("websocket dial with subprotocol auth failed: %v", err)
	}
	defer conn.CloseNow()

	if got := resp.Header.Get("Sec-WebSocket-Protocol"); got != wsAuthSubprotocol {
		t.Fatalf("Sec-WebSocket-Protocol response = %q, want %q", got, wsAuthSubprotocol)
	}
	if strings.Contains(resp.Header.Get("Sec-WebSocket-Protocol"), devToken) {
		t.Fatalf("response subprotocol leaked token")
	}
	// Read hello frame and verify url_sign feature is advertised.
	_, raw, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read hello: %v", err)
	}
	var hello struct {
		Type     string   `json:"type"`
		Features []string `json:"features"`
	}
	if err := json.Unmarshal(raw, &hello); err != nil {
		t.Fatalf("decode hello: %v", err)
	}
	if hello.Type != "hello" {
		t.Fatalf("first message type = %q, want hello", hello.Type)
	}
	foundFeature := false
	for _, f := range hello.Features {
		if f == "url_sign" {
			foundFeature = true
			break
		}
	}
	if !foundFeature {
		t.Fatalf("hello features missing url_sign: %v", hello.Features)
	}

	// Malformed persona-auth subprotocol fails closed (does not fall back to ?token=).
	badConn, badResp, badErr := websocket.Dial(ctx, wsURL+"&token="+url.QueryEscape(devToken), &websocket.DialOptions{
		Subprotocols: []string{wsAuthSubprotocol, wsAuthTokenPrefix + "!!!invalid!!!"},
	})
	if badErr == nil {
		badConn.CloseNow()
		t.Fatalf("malformed subprotocol unexpectedly succeeded")
	}
	if badResp != nil && badResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("malformed subprotocol status = %d, want 401", badResp.StatusCode)
	}
}

func TestSessionImageRedirectResignsSignedURL(t *testing.T) {
	store := newReadOnlyTestStore()
	m := readOnlyFakeNode(t, time.Now().UTC())
	h := newTestHub(t)
	h.store = store
	h.machines = []*Machine{m}
	h.byID = map[string]*Machine{m.cfg.ID: m}
	devToken := "jd_img_redirect_token_123456"
	if err := store.CreateDeviceToken(context.Background(), db.DeviceToken{
		ID: "dev_img1", Name: "Web", Kind: "web", Role: roleFull,
	}, hashToken(devToken)); err != nil {
		t.Fatal(err)
	}
	routes := h.routes()

	// readOnlyFakeNode returns Image{Mime: "image/png", Data: ...} with Preview: 0, Version: ""
	// so requesting ?preview=256 triggers the redirect fallback to the original URL.
	signedPreview, _, err := h.signURLForPrincipal(principal{
		ID: "dev_img1", Role: roleFull, Kind: "web", registeredDevice: true,
	}, "/api/v1/sessions/m1/s1/items/i1/image?preview=256&v=old", time.Now().UTC())
	if err != nil {
		t.Fatalf("sign preview URL: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, signedPreview, nil)
	req.RemoteAddr = "127.0.0.1:41003"
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("preview fallback status = %d %s, want 302", rec.Code, rec.Body.String())
	}
	loc := rec.Header().Get("Location")
	if strings.Contains(loc, "token=") || !strings.Contains(loc, "sig=v1.") || strings.Contains(loc, "preview=") {
		t.Fatalf("unexpected redirect Location: %s", loc)
	}
	// Follow the re-signed redirect URL — it must authenticate and return 200 image/png!
	followReq := httptest.NewRequest(http.MethodGet, loc, nil)
	followReq.RemoteAddr = "127.0.0.1:41003"
	followRec := httptest.NewRecorder()
	routes.ServeHTTP(followRec, followReq)
	if followRec.Code != http.StatusOK {
		t.Fatalf("follow re-signed redirect: got %d %s, want 200", followRec.Code, followRec.Body.String())
	}
	if ct := followRec.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("follow Content-Type = %q, want image/png", ct)
	}
	_ = proto.KindText
}
