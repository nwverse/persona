package hub

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proxyproto"
)

// syncBuffer is a log the servers' goroutines write to while the test reads it.
type syncBuffer struct {
	mu      sync.Mutex
	b       bytes.Buffer
	changed chan struct{}
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, err := s.b.Write(p)
	if s.changed != nil {
		close(s.changed)
		s.changed = nil
	}
	return n, err
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func (s *syncBuffer) Drain() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	text := s.b.String()
	s.b.Reset()
	return text
}

func (s *syncBuffer) WaitFor(text string, timeout time.Duration) bool {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		s.mu.Lock()
		if strings.Contains(s.b.String(), text) {
			s.mu.Unlock()
			return true
		}
		if s.changed == nil {
			s.changed = make(chan struct{})
		}
		changed := s.changed
		s.mu.Unlock()
		select {
		case <-changed:
		case <-timer.C:
			return false
		}
	}
}

func TestSyncBufferWaitFor(t *testing.T) {
	const target = "refused a connection"
	t.Run("already written", func(t *testing.T) {
		var logs syncBuffer
		_, _ = logs.Write([]byte(target))
		requireThat(t, logs.WaitFor(target, time.Second), "existing log not found")
	})
	t.Run("wait for the complete delayed log", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var logs syncBuffer
			done := make(chan bool, 2)
			for range 2 {
				go func() { done <- logs.WaitFor(target, 5*time.Second) }()
			}
			synctest.Wait()
			_, _ = logs.Write([]byte("unrelated log\nrefused a "))
			synctest.Wait()
			select {
			case <-done:
				t.Fatal("wait completed before the target was written")
			default:
			}
			_, _ = logs.Write([]byte("connection\n"))
			for range 2 {
				requireThat(t, <-done, "delayed log not found")
			}
		})
	})
	t.Run("missing log times out despite other writes", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var logs syncBuffer
			go func() {
				for range 2 {
					time.Sleep(2 * time.Second)
					_, _ = logs.Write([]byte("unrelated log\n"))
				}
			}()
			start := time.Now()
			requireThat(t, !logs.WaitFor(target, 5*time.Second), "missing log accepted")
			requireEqual(t, time.Since(start), 5*time.Second, "timeout")
		})
	})
}

// reserveProxyPlaintext keeps a listener bound until serveHTTP takes ownership.
func reserveProxyPlaintext(t *testing.T, h *Hub) {
	t.Helper()
	h.cfg.Public.TLSListen = "127.0.0.1:0"
	reserved, err := net.Listen("tcp", "127.0.0.1:0")
	requireNoError(t, err)
	t.Cleanup(func() { _ = reserved.Close() }) // Also covers a startup failure before serveHTTP takes ownership.
	h.public.testPlaintext = reserved
	h.cfg.Listen = reserved.Addr().String()
}

// proxyTestHub serves TLS and plaintext with address-scoped admin access.
func proxyTestHub(t *testing.T, pp *httpauth.ProxyProtocolConfig) (h *Hub, tlsURL, plainURL, pin string, logs *syncBuffer) {
	t.Helper()
	h, logs = prepareProxyTestHub(t, pp)
	runPublicTestHub(t, h)
	port, pin := h.tlsPin()
	return h, fmt.Sprintf("https://127.0.0.1:%d", port), "http://" + h.cfg.Listen, pin, logs
}

func prepareProxyTestHub(t *testing.T, pp *httpauth.ProxyProtocolConfig) (*Hub, *syncBuffer) {
	t.Helper()
	t.Setenv("PERSONA_ADMIN_ACCESS", "")
	h := newPublicTestHub(t)
	reserveProxyPlaintext(t, h)
	logs := &syncBuffer{}
	h.logger = log.New(logs, "", 0)
	h.cfg.Security = SecurityConfig{AuthFailures: 2, ProxyProtocol: pp}
	h.cfg.Admin = httpauth.AdminConfig{Access: httpauth.AccessCIDRs, CIDRs: []string{"192.0.2.0/24"}}
	h.admin.container = func() bool { return false }
	h.admin.prefixes = func() []httpauth.InterfacePrefix { return []httpauth.InterfacePrefix{} }
	h.devtok.onLink = func() []netip.Prefix { return []netip.Prefix{} }
	web := filepath.Join(h.cfg.dir, "web")
	requireNoError(t, os.MkdirAll(filepath.Join(web, "admin"), 0o755))
	_ = os.WriteFile(filepath.Join(web, "index.html"), []byte("CLIENT"), 0o644)
	_ = os.WriteFile(filepath.Join(web, "admin", "index.html"), []byte("ADMIN"), 0o644)
	return h, logs
}

// proxiedClient pins TLS and prefixes each new connection with the supplied PROXY header.
func proxiedClient(t *testing.T, pin string, header []byte) *http.Client {
	t.Helper()
	c := pinnedTestClient(pin)
	tr := c.Transport.(*http.Transport)
	tr.DisableKeepAlives = true
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err == nil && len(header) > 0 {
			if _, err = conn.Write(header); err != nil {
				_ = conn.Close()
			}
		}
		return conn, err
	}
	t.Cleanup(c.CloseIdleConnections)
	return c
}

func v1Header(src string) []byte {
	family := "TCP4"
	if strings.Contains(src, ":") {
		family = "TCP6"
	}
	dst := "192.0.2.1"
	if family == "TCP6" {
		dst = "2001:db8::1"
	}
	return []byte(fmt.Sprintf("PROXY %s %s %s 50000 443\r\n", family, src, dst))
}

func v2Header(src, dst netip.AddrPort) []byte {
	b := []byte("\r\n\r\n\x00\r\nQUIT\n\x21\x11\x00\x0c")
	s, d := src.Addr().As4(), dst.Addr().As4()
	b = append(append(b, s[:]...), d[:]...)
	b = binary.BigEndian.AppendUint16(b, src.Port())
	return binary.BigEndian.AppendUint16(b, dst.Port())
}

type probe struct {
	status int
	code   string
	body   string
	fields int // a JSON object's number of keys
	proto  int // HTTP major version
}

func get(t *testing.T, c *http.Client, url, token string) (probe, error) {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	if token != "" {
		req.Header = http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	}
	resp, err := c.Do(req)
	if err != nil {
		return probe{}, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	p := probe{status: resp.StatusCode, body: string(b), proto: resp.ProtoMajor}
	var obj map[string]any
	if json.Unmarshal(b, &obj) == nil {
		p.fields = len(obj)
		p.code, _ = obj["code"].(string)
	}
	return p, nil
}

func mustGet(t *testing.T, c *http.Client, url, token string) probe {
	t.Helper()
	p, err := get(t, c, url, token)
	requireThat(t, err == nil, "GET %s: %v", url, err)
	return p
}

func (p probe) wantStatus(t *testing.T, status int, code ...string) {
	t.Helper()
	requireThat(t, p.status == status && (len(code) == 0 || p.code == code[0]), "response %+v, want status %d, code %v", p, status, code)
}

func (p probe) wantHealth(t *testing.T, public bool) {
	t.Helper()
	p.wantStatus(t, http.StatusOK)
	requireThat(t, public && p.fields == 5 || !public && p.fields > 5, "health response %+v (public=%v)", p, public)
}

// The proxy on this machine passes on a client from the internet: the hub judges that client, not loopback.
func TestProxyProtocolEndToEnd(t *testing.T) {
	_, base, plain, pin, _ := proxyTestHub(t, &httpauth.ProxyProtocolConfig{From: []string{"127.0.0.1/32"}})

	public := proxiedClient(t, pin, v1Header("203.0.113.7"))
	mustGet(t, public, base+"/api/v1/health", "").wantHealth(t, true)
	mustGet(t, public, base+"/api/v1/machines", "test-token").wantStatus(t, 403, "master_token_local_only")
	requireEqual(t, mustGet(t, public, base+"/admin", "").body, "CLIENT", "admin UI out of scope")
	// Failed authentication counts against the client: blocked after security.auth_failures (2).
	var last probe
	for range 3 {
		last = mustGet(t, public, base+"/api/v1/machines", "bad-token")
	}
	requireThat(t, last.status == 429 && last.code == "rate_limited", "failures from the internet not limited: %+v", last)
	// A different client through the same proxy is not blocked with it.
	other := proxiedClient(t, pin, v1Header("2001:db8:77::7"))
	mustGet(t, other, base+"/api/v1/machines", "bad-token").wantStatus(t, 401)

	// v2, a client in admin.cidrs: the admin UI by its address, over TLS. Still not local for the master token.
	inScope := proxiedClient(t, pin, v2Header(netip.MustParseAddrPort("192.0.2.7:50000"), netip.MustParseAddrPort("192.0.2.1:443")))
	requireEqual(t, mustGet(t, inScope, base+"/admin", "").body, "ADMIN", "admin UI in scope")
	mustGet(t, inScope, base+"/api/v1/machines", "test-token").wantStatus(t, 403)

	// Straight to the TLS port from the trusted address, no header: refused.
	requireThat(t, resultError(get(t, proxiedClient(t, pin, nil), base+"/api/v1/health", "")) != nil, "a connection from the proxy's address without a header was served")

	local := proxiedClient(t, pin, v1Header("127.0.0.1"))
	for range 2 {
		requireEqual(t, mustGet(t, local, base+"/admin", "").body, "ADMIN", "loopback admin")
	}
	mustGet(t, http.DefaultClient, plain+"/api/v1/health", "").wantHealth(t, false)
	mustGet(t, http.DefaultClient, plain+"/api/v1/machines", "test-token").wantStatus(t, http.StatusOK)
}

func TestProxyProtocolPublicTLS(t *testing.T) {
	private := netip.AddrFrom4([4]byte{10, 20, 30, 7})
	ula := netip.AddrFrom16([16]byte{0xfd, 1, 0, 1, 0, 1, 0, 1, 15: 7})
	for _, tc := range []struct {
		name, config string
		public       bool
		masterStatus int
		masterCode   string
		failureLimit int
	}{
		{"default", `{"from":["127.0.0.1/32"]}`, false, 200, "", 401},
		{"public", `{"from":["127.0.0.1/32"],"public":true}`, true, 403, "master_token_local_only", 429},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var pp httpauth.ProxyProtocolConfig
			requireNoError(t, json.Unmarshal([]byte(tc.config), &pp))
			h, _ := prepareProxyTestHub(t, &pp)
			h.cfg.Admin.CIDRs = []string{netip.PrefixFrom(private, 24).Masked().String()}
			h.cfg.Security.TrustedCIDRs = []string{netip.PrefixFrom(ula, 64).Masked().String()}
			runPublicTestHub(t, h)
			port, pin := h.tlsPin()
			base := fmt.Sprintf("https://127.0.0.1:%d", port)
			ipv4 := proxiedClient(t, pin, v1Header(private.String()))
			ipv6 := proxiedClient(t, pin, proxyproto.AppendV2(nil, netip.AddrPortFrom(ula, 50000), netip.MustParseAddrPort("[2001:db8::1]:443")))
			ipv6.Transport.(*http.Transport).ForceAttemptHTTP2 = true

			for _, c := range []*http.Client{ipv4, ipv6} {
				p := mustGet(t, c, base+"/api/v1/health", "")
				requireThat(t, p.status == 200 && (p.fields == 5) == tc.public && !(c == ipv6 && p.proto != 2), "health: %+v", p)
				p = mustGet(t, c, base+"/api/v1/machines", h.cfg.Token)
				requireThat(t, p.status == tc.masterStatus && p.code == tc.masterCode, "master token: %+v", p)
			}
			requireEqual(t, mustGet(t, ipv4, base+"/admin", "").body, "ADMIN", "client in admin CIDR")
			requireEqual(t, mustGet(t, ipv6, base+"/admin", "").body, "CLIENT", "client outside admin CIDR")
			var last probe
			for range 3 {
				last = mustGet(t, ipv4, base+"/api/v1/machines", "bad-token")
			}
			if last.status != tc.failureLimit {
				t.Fatalf("repeated authentication failures: %+v, want %d", last, tc.failureLimit)
			}
			mustGet(t, ipv6, base+"/api/v1/machines", "bad-token").wantStatus(t, 401)
			for _, header := range [][]byte{
				v1Header("127.0.0.1"),
				proxyproto.AppendV2(nil, netip.AddrPort{}, netip.AddrPort{}),
			} {
				p, err := get(t, proxiedClient(t, pin, header), base+"/api/v1/health", "")
				if tc.public {
					requireThat(t, err != nil, "public mode admitted a local connection")
				} else {
					requireNoError(t, err)
					p.wantHealth(t, false)
				}
			}
		})
	}
}

type proxyTestListener struct {
	net.Listener
	peer net.Addr
}

func (l proxyTestListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return proxyTestPeer{Conn: conn, peer: l.peer}, nil
}

type proxyTestPeer struct {
	net.Conn
	peer net.Addr
}

func (c proxyTestPeer) RemoteAddr() net.Addr { return c.peer }

func TestProxyProtocolPublicPlaintext(t *testing.T) {
	pp := &httpauth.ProxyProtocolConfig{From: []string{"192.0.2.10"}, Listeners: []string{"http"}, Public: true}
	h, _ := prepareProxyTestHub(t, pp)
	// Give the plaintext listener a nonloopback proxy peer without requiring a second network interface.
	h.public.testPlaintext = proxyTestListener{
		Listener: h.public.testPlaintext,
		peer:     net.TCPAddrFromAddrPort(netip.MustParseAddrPort("192.0.2.10:50000")),
	}
	runPublicTestHub(t, h)
	_, pin := h.tlsPin()
	client := proxiedClient(t, pin, v1Header(ip4(10, 20, 30, 7)))
	mustGet(t, client, "http://"+h.cfg.Listen+"/api/v1/machines", h.cfg.Token).wantStatus(t, 403, "tls_required")
}

func TestProxyProtocolPublicAdminScope(t *testing.T) {
	t.Setenv("PERSONA_ADMIN_ACCESS", "")
	clientIP := ip4(10, 20, 30, 7)
	clientRange := clientIP + "/32"
	for _, tc := range []struct {
		name    string
		access  string
		cidrs   []string
		url     string
		inScope bool
	}{
		{"loopback", httpauth.AccessLoopback, nil, "https://example.com/admin", false},
		{"lan", httpauth.AccessLAN, nil, "https://example.com/admin", false},
		{"any with TLS", httpauth.AccessAny, nil, "https://example.com/admin", true},
		{"any on plaintext", httpauth.AccessAny, nil, "http://example.com/admin", false},
		{"matching CIDR", httpauth.AccessCIDRs, []string{clientRange}, "https://example.com/admin", true},
		{"different CIDR", httpauth.AccessCIDRs, []string{"192.0.2.0/24"}, "https://example.com/admin", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newPublicTestHub(t)
			h.cfg.Admin = httpauth.AdminConfig{Access: tc.access, CIDRs: tc.cidrs}
			h.cfg.Security.TrustedCIDRs = []string{clientRange}
			r := httptest.NewRequest(http.MethodGet, tc.url, nil)
			r.RemoteAddr = net.JoinHostPort(clientIP, "50000")
			requireThat(t, h.adminCore().LANSource(r), "direct trusted source is outside the admin LAN")
			r = r.WithContext(context.WithValue(r.Context(), publicProxyKey{}, true))
			requireEqual(t, h.adminCore().InScope(r), tc.inScope, "adminInScope")
			requireThat(t, !h.adminCore().LANSource(r), "relayed source is exempt from shared public admin limits")
			requireThat(t, h.adminCore().CanSetup(r) == (tc.access == httpauth.AccessCIDRs && tc.inScope), "setup must require an explicit CIDR match")
			if tc.access == httpauth.AccessCIDRs && tc.inScope {
				r.Header.Set("X-Forwarded-For", "192.0.2.7")
				requireThat(t, !h.adminCore().InScope(r), "an out-of-scope forwarding address did not narrow access")
			}
		})
	}
}

func TestProxyProtocolPublicMemberForwarding(t *testing.T) {
	center := newPublicTestHub(t)
	clientIP := ip4(10, 20, 30, 7)
	center.mesh.centerAPI.Store(center.requestAuth().Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checkEqual(t, r.Header.Get(hdrPeerSource), "public "+clientIP+" tls", "forwarded source")
		center.servePeerHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	target, err := url.Parse(server.URL)
	requireNoError(t, err)
	linkProxy := httputil.NewSingleHostReverseProxy(target)
	linkProxy.Director = func(r *http.Request) {
		r.URL.Scheme, r.URL.Host = target.Scheme, target.Host
		r.Header.Set(hdrPeerTTL, "1")
	}
	member := newPublicTestHub(t)
	centerID := center.hubID()
	member.peerComponent().SetRunningGroup(true, federation.Group{Center: centerID})
	member.peerComponent().SetLink(centerID, &federation.Link{Ctx: t.Context(), Proxy: linkProxy})
	member.mesh.view.Store(federation.NewTopologyView(member.hubID(), map[string]*federation.ViewHub{centerID: {Reachable: true, Next: centerID}}))
	r := httptest.NewRequest(http.MethodGet, "https://example.com/api/v1/machines", nil)
	r.RemoteAddr = net.JoinHostPort(clientIP, "50000")
	r.Header.Set("Authorization", "Bearer "+center.cfg.Token)
	r.Header.Set(hdrPeerSource, "lan "+clientIP+" tls")
	r = r.WithContext(context.WithValue(r.Context(), publicProxyKey{}, true))
	w := httptest.NewRecorder()
	member.memberForward(http.NotFoundHandler()).ServeHTTP(w, r)
	if w.Code != 403 || !strings.Contains(w.Body.String(), "master_token_local_only") {
		t.Fatalf("master token through a member: %d %s", w.Code, w.Body)
	}
}

// An inactive or untrusted proxy must not alter the peer seen by the hub.
func TestProxyProtocolOffOrUntrusted(t *testing.T) {
	for _, pp := range []*httpauth.ProxyProtocolConfig{nil, {From: []string{"192.0.2.10/32"}}, {From: []string{"192.0.2.10/32"}, Public: true}} {
		_, base, _, pin, _ := proxyTestHub(t, pp)
		if _, err := get(t, proxiedClient(t, pin, v1Header("192.0.2.7")), base+"/api/v1/health", ""); err == nil {
			t.Fatalf("%+v: a header from an untrusted address was read", pp)
		}
		direct := proxiedClient(t, pin, nil)
		mustGet(t, direct, base+"/api/v1/health", "").wantHealth(t, false)
		requireEqual(t, mustGet(t, direct, base+"/admin", "").body, "ADMIN", "p.body")
	}
}

func TestProxyProtocolServesReservedPlaintextListener(t *testing.T) {
	_, _, plain, _, _ := proxyTestHub(t, nil)
	mustGet(t, http.DefaultClient, plain+"/api/v1/health", "").wantHealth(t, false)
}

func TestProxyProtocolBadConfigStopsTheHub(t *testing.T) {
	h := newPublicTestHub(t)
	h.cfg.Public.TLSListen = "127.0.0.1:0"
	h.cfg.Security.ProxyProtocol = &httpauth.ProxyProtocolConfig{From: []string{"0.0.0.0/0"}}
	if err := h.startPublic(context.Background()); err == nil || !strings.Contains(err.Error(), "security.proxy_protocol") {
		t.Fatalf("startPublic: %v", err)
	}
	requireThat(t, h.public.listener == nil, "a listener was opened with a bad security.proxy_protocol")
}

func TestDoctorProxyProtocol(t *testing.T) {
	for _, tc := range []struct {
		pp   *httpauth.ProxyProtocolConfig
		tls  string
		want string
	}{
		{nil, ":19443", ""},
		{&httpauth.ProxyProtocolConfig{From: []string{"127.0.0.1/32"}}, ":19443", "正常｜security.proxy_protocol：读 127.0.0.1/32 发来的 PROXY 头"},
		{&httpauth.ProxyProtocolConfig{From: []string{"127.0.0.1/32"}}, "", "有问题｜security.proxy_protocol：只作用于 TLS 端口"},
		{&httpauth.ProxyProtocolConfig{From: []string{"127.0.0.1/32"}, Listeners: []string{"http"}}, ":19443", "有问题｜security.proxy_protocol：配置有误"},
	} {
		dir := t.TempDir()
		cfg := Config{Listen: ":18660", Public: PublicConfig{TLSListen: tc.tls}}
		cfg.Security.ProxyProtocol = tc.pp
		b, _ := json.Marshal(cfg)
		requireNoError(t, os.WriteFile(filepath.Join(dir, "hub.json"), b, 0o600))
		d := &doctorReport{l: i18n.ZhHans} // the wording the report had before it spoke other languages
		d.config(dir)
		out := reportText(d)
		if tc.want == "" {
			requireThat(t, !strings.Contains(out, "proxy_protocol"), "unset proxy_protocol reported:\n%s", out)
		} else if !strings.Contains(out, tc.want) {
			t.Fatalf("doctor output lacks %q:\n%s", tc.want, out)
		}
	}
}

func TestTrustedProxyHubIntegration(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	requireNoError(t, err)
	pubB64 := base64.RawURLEncoding.EncodeToString(pub)
	bad := newTestHub(t)
	bad.cfg.Security.TrustedProxy = &httpauth.TrustedProxyConfig{From: []string{"0.0.0.0/0"}, AssertionPublicKeys: map[string]string{"k1": pubB64}, AllowedSubjects: []string{"owner@example.com"}}
	if err := bad.startPublic(context.Background()); err == nil || !strings.Contains(err.Error(), "too broad") {
		t.Fatalf("startPublic invalid trusted_proxy = %v", err)
	}
	h := newTestHub(t)
	h.cfg.Security.TrustedProxy = &httpauth.TrustedProxyConfig{From: []string{"127.0.0.1/32"}, AssertionPublicKeys: map[string]string{"k1": pubB64}, AllowedSubjects: []string{"owner@example.com"}}
	h.public.trustedProxy, err = httpauth.NewProxyAssertionVerifier(h.cfg.Security.TrustedProxy, nil)
	requireNoError(t, err)
	sign := func(jti string) string {
		now := time.Now().Unix()
		hb, _ := json.Marshal(map[string]string{"alg": "EdDSA", "kid": "k1"})
		cb, _ := json.Marshal(map[string]any{"sub": "owner@example.com", "role": roleFull, "device_id": "web-1", "iat": now, "exp": now + 30, "jti": jti})
		in := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(cb)
		return in + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(priv, []byte(in)))
	}
	var gotID, gotHdr string
	protected := h.requestAuth().Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotID, gotHdr = principalOf(r.Context()).ID, r.Header.Get(httpauth.DefaultProxyAssertionHeader)
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodGet, "/api/v1/machines", nil)
	req.RemoteAddr, req.Header = "127.0.0.1:50001", admissionHeaders()
	req.Header.Set(httpauth.DefaultProxyAssertionHeader, sign("jti-hub-1"))
	rec := httptest.NewRecorder()
	protected.ServeHTTP(rec, req)
	requireThat(t, rec.Code == http.StatusOK && gotID == "proxy:web-1" && gotHdr == "", "code=%d id=%q hdr=%q", rec.Code, gotID, gotHdr)
	reqAdmin := httptest.NewRequest(http.MethodGet, "/api/v1/admin/network", nil)
	reqAdmin.RemoteAddr, reqAdmin.Header = "127.0.0.1:50002", admissionHeaders()
	reqAdmin.Header.Set(httpauth.DefaultProxyAssertionHeader, sign("jti-hub-admin"))
	recAdmin := httptest.NewRecorder()
	h.routes().ServeHTTP(recAdmin, reqAdmin)
	requireThat(t, recAdmin.Code != http.StatusOK, "admin accepted proxy assertion: %d", recAdmin.Code)
}
