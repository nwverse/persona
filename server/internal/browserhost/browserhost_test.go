package browserhost

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/netaddr"
)

func proxyClient(t *testing.T, p *Proxy) *http.Client {
	t.Helper()
	return proxyClientAuth(t, p, p.Auth().Username(), p.Auth().Password())
}

func proxyClientAuth(t *testing.T, p *Proxy, user, pass string) *http.Client {
	t.Helper()
	u, err := url.Parse("http://" + p.Addr())
	if err != nil {
		t.Fatal(err)
	}
	if user != "" || pass != "" {
		u.User = url.UserPassword(user, pass)
	}
	return &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(u), DisableKeepAlives: true},
		Timeout:   5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func proxyBasicHeader(user, pass string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
}

func rawProxyRequest(t *testing.T, addr, method, target, auth string) *http.Response {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	host := target
	if u, err := url.Parse(target); err == nil && u.Host != "" {
		host = u.Host
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s HTTP/1.1\r\nHost: %s\r\n", method, target, host)
	if auth != "" {
		fmt.Fprintf(&b, "Proxy-Authorization: %s\r\n", auth)
	}
	b.WriteString("Connection: close\r\n\r\n")
	if _, err := io.WriteString(c, b.String()); err != nil {
		t.Fatal(err)
	}
	res, err := http.ReadResponse(bufio.NewReader(c), &http.Request{Method: method})
	if err != nil {
		t.Fatalf("read raw %s %s response: %v", method, target, err)
	}
	_, _ = io.Copy(io.Discard, res.Body)
	res.Body.Close()
	return res
}

// SSRF regression suite: with allowPrivate=false every loopback, RFC1918, link-local, CGNAT, metadata IP and
// IPv4-mapped IPv6 destination is refused before a TCP connection exists, while explicit private-network allowance
// never unlocks cloud metadata.
func TestProxySSRFPolicyBlocksPrivateAndMetadata(t *testing.T) {
	var hits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, "hello")
	}))
	defer target.Close()

	strict, err := StartProxy(false)
	if err != nil {
		t.Fatal(err)
	}
	defer strict.Close()
	client := proxyClient(t, strict)

	blocked := []string{
		target.URL,
		"http://127.0.0.1:80/",
		"http://localhost:80/",
		"http://[::1]:80/",
		"http://10.0.0.5/",
		"http://172.16.0.1/",
		"http://192.168.1.1/",
		"http://169.254.1.1/",
		"http://[fe80::1]/",
		"http://100.64.0.1/",
		"http://169.254.169.254/latest/meta-data/",
		"http://100.100.100.200/latest/meta-data/",
		"http://metadata.google.internal/computeMetadata/v1/",
		"http://[fd00:ec2::254]/",
		"http://[::ffff:127.0.0.1]:80/",
		"http://[::ffff:10.0.0.5]/",
		"http://[::ffff:169.254.169.254]/",
	}
	for _, raw := range blocked {
		res, err := client.Get(raw)
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusForbidden {
			t.Errorf("%s status = %d, want 403", raw, res.StatusCode)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("blocked private targets were dialed %d times", hits.Load())
	}

	// Explicit private allowance lets loopback work but never metadata, including IPv4-mapped IPv6 metadata.
	open, err := StartProxy(true)
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	openClient := proxyClient(t, open)
	res, err := openClient.Get(target.URL)
	if err != nil {
		t.Fatalf("allowed loopback request: %v", err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || string(body) != "hello" || hits.Load() != 1 {
		t.Fatalf("allowed target: %d %q hits=%d", res.StatusCode, body, hits.Load())
	}
	for _, raw := range []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://[::ffff:169.254.169.254]/",
		"http://metadata.google.internal/",
	} {
		res, err := openClient.Get(raw)
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusForbidden {
			t.Errorf("%s with allowPrivate status = %d, want 403", raw, res.StatusCode)
		}
	}
}

func TestProxyRejectsNonHTTPSchemesAndUnauthenticatedRequests(t *testing.T) {
	p, err := StartProxy(true)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	auth := proxyBasicHeader(p.Auth().Username(), p.Auth().Password())
	for _, target := range []string{
		"file:///etc/passwd",
		"chrome://settings",
		"data:text/html,hi",
		"blob:https://example.com/1",
		"ftp://example.com/x",
	} {
		res := rawProxyRequest(t, p.Addr(), "GET", target, auth)
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("%s status = %d, want 400", target, res.StatusCode)
		}
	}

	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("Proxy-Authorization") != "" {
			t.Errorf("proxy credential reached upstream")
		}
		_, _ = io.WriteString(w, "ok")
	}))
	defer upstream.Close()
	other, err := StartProxy(true)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if p.Auth().Username() == other.Auth().Username() && p.Auth().Password() == other.Auth().Password() {
		t.Fatal("two proxies share one credential")
	}
	for _, tc := range []struct {
		name, method, target, auth string
	}{
		{"no credentials", "GET", upstream.URL, ""},
		{"wrong password", "GET", upstream.URL, proxyBasicHeader(p.Auth().Username(), "wrong")},
		{"other proxy credential", "GET", upstream.URL, proxyBasicHeader(other.Auth().Username(), other.Auth().Password())},
		{"connect without credentials", "CONNECT", "127.0.0.1:443", ""},
	} {
		res := rawProxyRequest(t, p.Addr(), tc.method, tc.target, tc.auth)
		if res.StatusCode != http.StatusProxyAuthRequired {
			t.Fatalf("%s: status = %d, want 407", tc.name, res.StatusCode)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("unauthenticated requests reached the target %d times", hits.Load())
	}
	if len(p.Auth().Username()) < 8 || len(p.Auth().Password()) != 64 {
		t.Fatalf("weak credential user=%q passlen=%d", p.Auth().Username(), len(p.Auth().Password()))
	}
	if raw, err := hex.DecodeString(p.Auth().Password()); err != nil || len(raw) != 32 {
		t.Fatalf("password is not 32 random bytes in hex: %v", err)
	}
}

// A 3xx redirect into loopback is blocked when the client follows it through the proxy with allowPrivate=false.
func TestProxyBlocksRedirectIntoPrivateNetwork(t *testing.T) {
	var secretHits atomic.Int32
	secret := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secretHits.Add(1)
		_, _ = io.WriteString(w, "secret")
	}))
	defer secret.Close()

	p, err := StartProxy(false)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	// The public literal passes URL validation; route it to a local server that redirects to loopback.
	redirectServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, secret.URL+"/secret", http.StatusFound)
	}))
	defer redirectServer.Close()
	p.transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, redirectServer.Listener.Addr().String())
	}
	client := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: p.Addr(), User: url.UserPassword(p.Auth().Username(), p.Auth().Password())}), DisableKeepAlives: true},
		Timeout:   5 * time.Second,
	}
	res, err := client.Get("http://93.184.216.34/redirect")
	if err != nil {
		t.Fatalf("redirect request: %v", err)
	}
	_, _ = io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("redirected private target status = %d, want 403", res.StatusCode)
	}
	if secretHits.Load() != 0 {
		t.Fatalf("redirected private target was reached %d times", secretHits.Load())
	}
}

// DNS rebinding defense: the connect-time Control callback inspects the concrete IP the resolver returned.
func TestProxyDialControlChecksResolvedIP(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	strict, err := StartProxy(false)
	if err != nil {
		t.Fatal(err)
	}
	defer strict.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := strict.DialContext(ctx, "tcp", net.JoinHostPort("localhost", fmt.Sprint(port))); !errors.Is(err, netaddr.ErrPrivateBlocked) {
		t.Fatalf("rebinding host resolving privately: %v, want ErrPrivateBlocked", err)
	}
	if _, err := strict.DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", fmt.Sprint(port))); !errors.Is(err, netaddr.ErrPrivateBlocked) {
		t.Fatalf("loopback literal: %v, want ErrPrivateBlocked", err)
	}
	open, err := StartProxy(true)
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	if c, err := open.DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", fmt.Sprint(port))); err != nil {
		t.Fatalf("allowed dial: %v", err)
	} else {
		c.Close()
	}
	for _, tc := range []struct {
		addr         string
		allowPrivate bool
		want         error
	}{
		{"169.254.169.254:80", false, netaddr.ErrMetadataBlocked},
		{"169.254.169.254:80", true, netaddr.ErrMetadataBlocked},
		{"[::ffff:169.254.169.254]:80", false, netaddr.ErrMetadataBlocked},
		{"[::ffff:127.0.0.1]:80", false, netaddr.ErrPrivateBlocked},
		{"100.100.100.200:80", true, netaddr.ErrMetadataBlocked},
		{"10.0.0.1:443", false, netaddr.ErrPrivateBlocked},
		{"172.16.0.1:443", false, netaddr.ErrPrivateBlocked},
		{"192.168.1.1:443", false, netaddr.ErrPrivateBlocked},
		{"169.254.1.1:443", false, netaddr.ErrPrivateBlocked},
		{"10.0.0.1:443", true, nil},
		{"not-an-ip:80", true, netaddr.ErrPrivateBlocked},
	} {
		if err := CheckProxyDialAddr(tc.addr, tc.allowPrivate); !errors.Is(err, tc.want) {
			t.Errorf("CheckProxyDialAddr(%q, %v) = %v, want %v", tc.addr, tc.allowPrivate, err, tc.want)
		}
	}
}

func TestProxyFlagsKeepCredentialOutOfArguments(t *testing.T) {
	p, err := StartProxy(true)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	flags := ProxyFlags(p.Addr())
	joined := " " + strings.Join(flags, " ") + " "
	for _, want := range []string{
		"--proxy-server=http://" + p.Addr(),
		"--proxy-bypass-list=<-loopback>",
		"--disable-quic",
		"--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1",
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
	} {
		if !strings.Contains(joined, " "+want+" ") {
			t.Errorf("ProxyFlags missing %q: %v", want, flags)
		}
	}
	if strings.Contains(joined, p.Auth().Username()) || strings.Contains(joined, p.Auth().Password()) {
		t.Fatalf("ProxyFlags leaked the proxy credential: %v", flags)
	}
}

func TestPlaywrightBrowserDiscoveryNewestFirst(t *testing.T) {
	cache := t.TempDir()
	for _, tag := range []string{"chromium-100", "chromium-200"} {
		if err := os.MkdirAll(filepath.Join(cache, tag), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	bins := PlaywrightBrowsers(cache)
	var paths []string
	for _, b := range bins {
		paths = append(paths, b.Path())
	}
	if len(paths) == 0 || !strings.Contains(paths[0], "chromium-200") {
		t.Fatalf("PlaywrightBrowsers = %v, want newest chromium-200 first", paths)
	}
}

func TestEnsureProfilePolicySeparationAndSymlinkRefusal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the user state folder is LocalAppData on Windows")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	strict, err := EnsureProfile("test-browser", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	private, err := EnsureProfile("test-browser", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strict.Dir() == private.Dir() || !strings.HasSuffix(strict.Dir(), string(filepath.Separator)+"strict") ||
		!strings.HasSuffix(private.Dir(), string(filepath.Separator)+"private-allowed") {
		t.Fatalf("profiles strict=%q private=%q are not separate policy folders", strict.Dir(), private.Dir())
	}
	for _, dir := range []string{strict.Dir(), private.Dir()} {
		st, err := os.Lstat(dir)
		if err != nil || !st.IsDir() || st.Mode().Perm() != 0o700 {
			t.Fatalf("profile %s: %v (%v), want 0700 directory", dir, st, err)
		}
	}

	// A symlink planted at the policy folder is refused; the other policy remains usable.
	if err := os.RemoveAll(strict.Dir()); err != nil {
		t.Fatal(err)
	}
	theirs := t.TempDir()
	if err := os.Symlink(theirs, strict.Dir()); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureProfile("test-browser", false, nil); err == nil {
		t.Fatal("symlinked policy profile was accepted")
	}
	if _, err := EnsureProfile("test-browser", true, nil); err != nil {
		t.Fatalf("private-allowed profile failed beside strict symlink: %v", err)
	}

	// A loose mode folder is refused too.
	if err := os.Remove(strict.Dir()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(strict.Dir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(strict.Dir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureProfile("test-browser", false, nil); err == nil {
		t.Fatal("world-readable policy profile was accepted")
	}
}
