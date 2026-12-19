package hub

import (
	"bytes"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit"
)

// A preview's request with a body (a form, an upload) gets the dev server's whole answer even when the proxy's
// transport is slow to finish with the body: it reads a body up to its length and then once more to see it end, and Go's
// HTTP/1 server closed the body as the answer started, cutting the answer off (#28469). The grant and its cookie come
// from the hub's own listeners; the request then goes through the handler they serve, held by testkit.HoldBodyEnd.
func TestPreviewBodyOutlivesTheAnswer(t *testing.T) {
	store := newPreviewTokenStore()
	devTok := addTestDeviceToken(t, store, "dev_web1", "web", roleFull)
	certDir := t.TempDir()
	wildCert, wildKey, _ := generateTestCertFiles(t, certDir, "wild", []string{"*.preview.example.test"})
	hubCert, hubKey, _ := generateTestCertFiles(t, certDir, "hub", []string{"hub.example.test"})
	h := newPreviewOriginTestHub(t, t.TempDir(), store)
	h.cfg.Listen = "127.0.0.1:0"
	h.cfg.Public = PublicConfig{TLSListen: "127.0.0.1:0", CertFile: hubCert, KeyFile: hubKey}
	h.cfg.Preview = PreviewConfig{Domain: "preview.example.test", CertFile: wildCert, KeyFile: wildKey}

	answer := bytes.Repeat([]byte("abcdefghijklmnopq"), 40<<10)
	dev := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
		for b := answer; len(b) > 0; {
			piece := b[:min(len(b), 16<<10)]
			b = b[len(piece):]
			if _, err := w.Write(piece); err != nil {
				return
			}
			w.(http.Flusher).Flush()
		}
	}))
	t.Cleanup(dev.Close)
	port := dev.Listener.Addr().(*net.TCPAddr).Port
	portNode(t, h, []proto.Session{{SessionID: "s1", Ports: []proto.Port{{Port: port, Title: "Dev"}}}})
	runPublicTestHub(t, h)

	tlsPort, _ := h.tlsPin()
	tlsAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(tlsPort))
	hubOrigin := "https://hub.example.test:" + strconv.Itoa(tlsPort)
	insecureTLS := &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}
	noRedir := hostMappedClient(tlsAddr, insecureTLS, nil, false)
	defer noRedir.CloseIdleConnections()
	res, grant := requestPreviewGrant(t, noRedir, hubOrigin, devTok, "m1", port, "/", hubOrigin)
	if res.StatusCode != http.StatusOK || grant.URL == "" {
		t.Fatalf("grant: %d %+v", res.StatusCode, grant)
	}
	redeem, err := noRedir.Get(grant.URL)
	if err != nil {
		t.Fatal(err)
	}
	redeem.Body.Close()
	var cookie *http.Cookie
	for _, c := range redeem.Cookies() {
		if c.Name == previewCookieName {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatalf("no %s cookie: %d %v", previewCookieName, redeem.StatusCode, redeem.Header.Values("Set-Cookie"))
	}

	held := httptest.NewUnstartedServer(testkit.HoldBodyEnd(idleBodies(h.routes())))
	held.StartTLS() // EnableHTTP2 is off: HTTP/1.1, as the plain listener and a front proxy reach the hub
	t.Cleanup(held.Close)
	jar, _ := cookiejar.New(nil)
	origin, _ := url.Parse(grant.Origin)
	jar.SetCookies(origin, []*http.Cookie{cookie})
	browser := hostMappedClient(held.Listener.Addr().String(), insecureTLS, jar, true)
	defer browser.CloseIdleConnections()
	for i := range 3 {
		resp, err := browser.Post(grant.Origin+"/upload", "application/json", strings.NewReader(`{"name":"draft"}`))
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || err != nil || !bytes.Equal(b, answer) {
			t.Fatalf("request %d: %d, %d of %d bytes, %v", i, resp.StatusCode, len(b), len(answer), err)
		}
	}
}
