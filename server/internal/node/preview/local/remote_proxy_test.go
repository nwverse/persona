package local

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
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/netaddr"
)

func proxyClient(t *testing.T, p *remoteProxy) *http.Client {
	t.Helper()
	return proxyClientAuth(t, p, p.auth.user, p.auth.pass)
}

func proxyClientAuth(t *testing.T, p *remoteProxy, user, pass string) *http.Client {
	t.Helper()
	u, err := url.Parse("http://" + p.addr())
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

// rawProxyRequest sends one raw request to the proxy and returns the response status and headers. Only used for
// responses the proxy answers itself (407, 403, 400); 200 tunnels are read by their own test.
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

func TestRemoteProxyHTTPPolicy(t *testing.T) {
	var hits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, "hello")
	}))
	defer target.Close()

	strict, err := startRemoteProxy(false)
	if err != nil {
		t.Fatal(err)
	}
	defer strict.close()
	client := proxyClient(t, strict)

	// Loopback target: blocked before any connection when private networks are not allowed.
	res, err := client.Get(target.URL)
	if err != nil {
		t.Fatalf("proxy request: %v", err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("private target status = %d, want 403", res.StatusCode)
	}
	if hits.Load() != 0 {
		t.Fatalf("blocked private target was dialed %d times", hits.Load())
	}

	for _, raw := range []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://100.100.100.200/latest/meta-data/",
		"http://metadata.google.internal/computeMetadata/v1/",
	} {
		res, err := client.Get(raw)
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusForbidden {
			t.Fatalf("%s status = %d, want 403", raw, res.StatusCode)
		}
	}

	// Explicit private-network allowance lets loopback work but never metadata.
	open, err := startRemoteProxy(true)
	if err != nil {
		t.Fatal(err)
	}
	defer open.close()
	openClient := proxyClient(t, open)
	res, err = openClient.Get(target.URL)
	if err != nil {
		t.Fatalf("allowed loopback request: %v", err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || string(body) != "hello" || hits.Load() != 1 {
		t.Fatalf("allowed target: %d %q hits=%d", res.StatusCode, body, hits.Load())
	}
	res, err = openClient.Get("http://169.254.169.254/latest/meta-data/")
	if err != nil {
		t.Fatalf("metadata request: %v", err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("metadata with allowPrivate status = %d, want 403", res.StatusCode)
	}
}

func TestRemoteProxyConnectPolicy(t *testing.T) {
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		for {
			c, err := echo.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				buf := make([]byte, 16)
				n, _ := c.Read(buf)
				_, _ = c.Write(buf[:n])
			}()
		}
	}()

	sendConnect := func(addr, target, auth string) string {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(3 * time.Second))
		req := fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n", target, target)
		if auth != "" {
			req += "Proxy-Authorization: " + auth + "\r\n"
		}
		fmt.Fprintf(c, "%s\r\n", req)
		line, _ := bufio.NewReader(c).ReadString('\n')
		return line
	}

	strict, err := startRemoteProxy(false)
	if err != nil {
		t.Fatal(err)
	}
	defer strict.close()
	if line := sendConnect(strict.addr(), echo.Addr().String(), proxyBasicHeader(strict.auth.user, strict.auth.pass)); !strings.Contains(line, "403") {
		t.Fatalf("loopback CONNECT without allowance: %q", line)
	}
	if line := sendConnect(strict.addr(), "169.254.169.254:443", proxyBasicHeader(strict.auth.user, strict.auth.pass)); !strings.Contains(line, "403") {
		t.Fatalf("metadata CONNECT: %q", line)
	}
	if line := sendConnect(strict.addr(), "metadata.google.internal:443", proxyBasicHeader(strict.auth.user, strict.auth.pass)); !strings.Contains(line, "403") {
		t.Fatalf("metadata host CONNECT: %q", line)
	}

	open, err := startRemoteProxy(true)
	if err != nil {
		t.Fatal(err)
	}
	defer open.close()
	if line := sendConnect(open.addr(), echo.Addr().String(), proxyBasicHeader(open.auth.user, open.auth.pass)); !strings.Contains(line, "200") {
		t.Fatalf("allowed loopback CONNECT: %q", line)
	}
	if line := sendConnect(open.addr(), "169.254.169.254:443", proxyBasicHeader(open.auth.user, open.auth.pass)); !strings.Contains(line, "403") {
		t.Fatalf("metadata CONNECT with allowance: %q", line)
	}
}

// The proxy's dialer checks the concrete resolved IP through net.Dialer.Control before connecting, so a hostname
// that resolves privately (DNS rebinding or split horizon) is refused even when the earlier URL check was passed.
func TestRemoteProxyDialControlChecksResolvedIP(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	strict, err := startRemoteProxy(false)
	if err != nil {
		t.Fatal(err)
	}
	defer strict.close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := strict.dialContext(ctx, "tcp", net.JoinHostPort("localhost", fmt.Sprint(port))); !errors.Is(err, netaddr.ErrPrivateBlocked) {
		t.Fatalf("private resolved IP: %v, want ErrPrivateBlocked", err)
	}
	if _, err := strict.dialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", fmt.Sprint(port))); !errors.Is(err, netaddr.ErrPrivateBlocked) {
		t.Fatalf("loopback literal: %v, want ErrPrivateBlocked", err)
	}

	open, err := startRemoteProxy(true)
	if err != nil {
		t.Fatal(err)
	}
	defer open.close()
	c, err := open.dialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", fmt.Sprint(port)))
	if err != nil {
		t.Fatalf("allowed dial: %v", err)
	}
	c.Close()

	for _, tc := range []struct {
		addr         string
		allowPrivate bool
		want         error
	}{
		{"169.254.169.254:80", false, netaddr.ErrMetadataBlocked},
		{"169.254.169.254:80", true, netaddr.ErrMetadataBlocked},
		{"100.100.100.200:80", true, netaddr.ErrMetadataBlocked},
		{"10.0.0.1:443", false, netaddr.ErrPrivateBlocked},
		{"10.0.0.1:443", true, nil},
		{"not-an-ip:80", true, netaddr.ErrPrivateBlocked},
	} {
		if err := checkProxyDialAddr(tc.addr, tc.allowPrivate); !errors.Is(err, tc.want) {
			t.Errorf("checkProxyDialAddr(%q, %v) = %v, want %v", tc.addr, tc.allowPrivate, err, tc.want)
		}
	}
}

// Any scheme other than http/https is refused by the proxy, including absolute-form non-http request targets.
func TestRemoteProxyRejectsNonHTTPSchemes(t *testing.T) {
	p, err := startRemoteProxy(true)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	c, err := net.Dial("tcp", p.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	fmt.Fprintf(c, "GET file:///etc/passwd HTTP/1.1\r\nHost: x\r\nProxy-Authorization: %s\r\n\r\n", proxyBasicHeader(p.auth.user, p.auth.pass))
	line, _ := bufio.NewReader(c).ReadString('\n')
	if !strings.Contains(line, "400") {
		t.Fatalf("file scheme through proxy: %q", line)
	}
}

// Every remote browser proxy demands a fresh random Basic credential on both ordinary HTTP forwarding and CONNECT
// tunnels; an unauthenticated local process cannot borrow the allowed-private-network proxy. The credential is
// stripped before an HTTP request reaches its destination.
func TestRemoteProxyRequiresRandomBasicAuth(t *testing.T) {
	var hits atomic.Int32
	var leaked atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("Proxy-Authorization") != "" || r.Header.Get("Authorization") != "" {
			leaked.Store(true)
		}
		_, _ = io.WriteString(w, "hello")
	}))
	defer target.Close()

	open, err := startRemoteProxy(true)
	if err != nil {
		t.Fatal(err)
	}
	defer open.close()
	other, err := startRemoteProxy(true)
	if err != nil {
		t.Fatal(err)
	}
	defer other.close()

	for _, p := range []*remoteProxy{open, other} {
		if len(p.auth.user) < 8 || len(p.auth.pass) != 64 {
			t.Fatalf("credential sizes user=%d pass=%d, want random user and 32-byte hex password", len(p.auth.user), len(p.auth.pass))
		}
		if raw, err := hex.DecodeString(p.auth.pass); err != nil || len(raw) != 32 {
			t.Fatalf("password is not 32 random bytes in hex: %q (%v)", p.auth.pass, err)
		}
	}
	if open.auth.user == other.auth.user && open.auth.pass == other.auth.pass {
		t.Fatal("two proxy instances share a credential")
	}

	const realm = `Basic realm="persona-remote-preview"`
	for _, tc := range []struct {
		name   string
		method string
		target string
		auth   string
	}{
		{"http without credentials", "GET", target.URL + "/path?q=1", ""},
		{"http with wrong password", "GET", target.URL + "/path", proxyBasicHeader(open.auth.user, "wrong")},
		{"http with another proxy's credential", "GET", target.URL + "/path", proxyBasicHeader(other.auth.user, other.auth.pass)},
		{"connect without credentials", "CONNECT", "127.0.0.1:443", ""},
		{"connect with wrong password", "CONNECT", "127.0.0.1:443", proxyBasicHeader(open.auth.user, "wrong")},
		{"connect with another proxy's credential", "CONNECT", "127.0.0.1:443", proxyBasicHeader(other.auth.user, other.auth.pass)},
	} {
		res := rawProxyRequest(t, open.addr(), tc.method, tc.target, tc.auth)
		if res.StatusCode != http.StatusProxyAuthRequired {
			t.Fatalf("%s: status = %d, want 407", tc.name, res.StatusCode)
		}
		if got := res.Header.Get("Proxy-Authenticate"); got != realm {
			t.Fatalf("%s: Proxy-Authenticate = %q, want %q", tc.name, got, realm)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("unauthenticated requests reached the target %d times", hits.Load())
	}

	// Wrong credentials through a real proxy client are refused the same way.
	res, err := proxyClientAuth(t, open, open.auth.user, "wrong").Get(target.URL)
	if err != nil {
		t.Fatalf("wrong-credential request: %v", err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusProxyAuthRequired {
		t.Fatalf("wrong-credential client status = %d, want 407", res.StatusCode)
	}

	// Correct credentials are forwarded, and the proxy credential is stripped before the origin sees the request.
	res, err = proxyClient(t, open).Get(target.URL)
	if err != nil {
		t.Fatalf("authenticated request: %v", err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || string(body) != "hello" || hits.Load() != 1 {
		t.Fatalf("authenticated target: %d %q hits=%d", res.StatusCode, body, hits.Load())
	}
	if leaked.Load() {
		t.Fatal("the proxy credential reached the upstream origin")
	}
}
