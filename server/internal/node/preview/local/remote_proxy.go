package local

// The network guard of the remote URL browser (docs/web/preview.md "Remote URL browser"). The remote browser runs
// with this loopback-only forwarding proxy as its HTTP proxy, so every connection the page makes — the first
// navigation, a 3xx redirect, a subresource, a WebSocket tunnel — is checked before any TCP connection exists:
// only http and https, never a cloud metadata address, and never a private, loopback, link-local, CGNAT or
// unspecified address unless the owner explicitly allowed private networks for that preview. The hostname is
// validated with netaddr.Validate, and net.Dialer.Control re-checks the address the resolver actually returned at
// the moment of connecting, so a DNS answer that changes between validation and connect (DNS rebinding) fails
// closed.

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nwverse/persona/server/internal/netaddr"
	"github.com/nwverse/persona/server/internal/osproc"
)

// remoteProxyAuth is the per-instance Basic credential the loopback proxy demands and the remote browser's tab
// answers through CDP Fetch.authRequired. It stays in memory: never in a command-line argument or a log line.
type remoteProxyAuth struct {
	user string
	pass string
}

// newRemoteProxyAuth makes a random per-proxy username and a 32-byte random password (hex encoded).
func newRemoteProxyAuth() (remoteProxyAuth, error) {
	var u [12]byte
	if _, err := rand.Read(u[:]); err != nil {
		return remoteProxyAuth{}, err
	}
	var p [32]byte
	if _, err := rand.Read(p[:]); err != nil {
		return remoteProxyAuth{}, err
	}
	return remoteProxyAuth{user: hex.EncodeToString(u[:]), pass: hex.EncodeToString(p[:])}, nil
}

// authorized reports whether a Proxy-Authorization header carries this proxy's Basic credential, comparing both
// fields in constant time.
func (a remoteProxyAuth) authorized(header string) bool {
	scheme, encoded, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Basic") || a.user == "" || a.pass == "" {
		return false
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return false
	}
	user, pass, ok := strings.Cut(string(raw), ":")
	if !ok {
		return false
	}
	userOK := subtle.ConstantTimeCompare([]byte(user), []byte(a.user))
	passOK := subtle.ConstantTimeCompare([]byte(pass), []byte(a.pass))
	return userOK&passOK == 1
}

// remoteProxy is one running loopback forwarding proxy.
type remoteProxy struct {
	allowPrivate bool
	auth         remoteProxyAuth
	ln           net.Listener
	srv          *http.Server
	transport    *http.Transport
}

// startRemoteProxy listens on 127.0.0.1:0 with the private-network policy fixed for this browser instance and a
// fresh random credential that every local client must present.
func startRemoteProxy(allowPrivate bool) (*remoteProxy, error) {
	auth, err := newRemoteProxyAuth()
	if err != nil {
		return nil, err
	}
	ln, err := osproc.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	p := &remoteProxy{allowPrivate: allowPrivate, auth: auth, ln: ln}
	p.transport = &http.Transport{
		Proxy:                 nil,
		DialContext:           p.dialContext,
		ForceAttemptHTTP2:     false,
		DisableCompression:    true,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		IdleConnTimeout:       30 * time.Second,
		MaxIdleConns:          32,
	}
	p.srv = &http.Server{
		Handler:           http.HandlerFunc(p.handle),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() { _ = p.srv.Serve(ln) }()
	return p, nil
}

func (p *remoteProxy) addr() string { return p.ln.Addr().String() }

func (p *remoteProxy) close() {
	if p == nil {
		return
	}
	_ = p.srv.Close()
	p.transport.CloseIdleConnections()
}

// dialContext dials addr through a dialer whose Control callback sees the concrete IP the resolver produced and
// refuses it before the TCP connect when it violates the policy.
func (p *remoteProxy) dialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	allowPrivate := p.allowPrivate
	d := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			return checkProxyDialAddr(address, allowPrivate)
		},
	}
	return d.DialContext(ctx, network, addr)
}

func checkProxyDialAddr(address string, allowPrivate bool) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return netaddr.ErrPrivateBlocked
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return netaddr.ErrPrivateBlocked // fail closed: a resolved TCP address is always an IP
	}
	return netaddr.CheckAddr(ip, allowPrivate)
}

// checkTarget validates a candidate request URL for the proxy's policy. A non-http(s) scheme is invalid.
func (p *remoteProxy) checkTarget(raw string) error {
	_, err := netaddr.Validate(raw, p.allowPrivate, netaddr.WithTimeout(3*time.Second))
	return err
}

func (p *remoteProxy) handle(w http.ResponseWriter, r *http.Request) {
	// Both ordinary HTTP forwarding and CONNECT tunnels must authenticate: an unauthenticated local process or
	// another OS user must not be able to borrow the allowed-private-network proxy.
	if !p.auth.authorized(r.Header.Get("Proxy-Authorization")) {
		w.Header().Set("Proxy-Authenticate", `Basic realm="persona-remote-preview"`)
		http.Error(w, http.StatusText(http.StatusProxyAuthRequired), http.StatusProxyAuthRequired)
		return
	}
	if r.Method == http.MethodConnect {
		p.handleConnect(w, r)
		return
	}
	p.handleHTTP(w, r)
}

func (p *remoteProxy) handleHTTP(w http.ResponseWriter, r *http.Request) {
	if !r.URL.IsAbs() || r.URL.Scheme != "http" || r.URL.Host == "" {
		http.Error(w, "only http and https destinations are allowed", http.StatusBadRequest)
		return
	}
	if err := p.checkTarget(r.URL.String()); err != nil {
		writeProxyPolicyError(w, err)
		return
	}
	out := r.Clone(r.Context())
	out.RequestURI = ""
	if out.Host == "" {
		out.Host = out.URL.Host
	}
	for _, h := range []string{"Proxy-Connection", "Proxy-Authorization", "Connection", "Upgrade", "Keep-Alive", "TE", "Trailer", "Transfer-Encoding"} {
		out.Header.Del(h)
	}
	res, err := p.transport.RoundTrip(out)
	if err != nil {
		if errors.Is(err, netaddr.ErrMetadataBlocked) || errors.Is(err, netaddr.ErrPrivateBlocked) || errors.Is(err, netaddr.ErrInvalidURL) {
			writeProxyPolicyError(w, err)
			return
		}
		http.Error(w, "upstream request failed", http.StatusBadGateway)
		return
	}
	defer res.Body.Close()
	for k, vs := range res.Header {
		if isHopHeader(k) {
			continue
		}
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(res.StatusCode)
	_, _ = io.Copy(w, res.Body)
}

func (p *remoteProxy) handleConnect(w http.ResponseWriter, r *http.Request) {
	authority := r.Host
	if authority == "" {
		authority = r.URL.Host
	}
	host, port, err := net.SplitHostPort(authority)
	if err != nil || host == "" || !proxyPortValid(port) {
		http.Error(w, "bad tunnel target", http.StatusBadRequest)
		return
	}
	target := net.JoinHostPort(host, port)
	if err := p.checkTarget("https://" + target); err != nil {
		writeProxyPolicyError(w, err)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "tunneling is unavailable", http.StatusInternalServerError)
		return
	}
	conn, _, err := hj.Hijack()
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	upstream, err := p.dialContext(ctx, "tcp", target)
	cancel()
	if err != nil {
		status := "502 Bad Gateway"
		if errors.Is(err, netaddr.ErrMetadataBlocked) || errors.Is(err, netaddr.ErrPrivateBlocked) || errors.Is(err, netaddr.ErrInvalidURL) {
			status = "403 Forbidden"
		}
		_, _ = conn.Write([]byte("HTTP/1.1 " + status + "\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"))
		_ = conn.Close()
		return
	}
	if _, err := conn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		_ = upstream.Close()
		_ = conn.Close()
		return
	}
	go func() {
		defer upstream.Close()
		defer conn.Close()
		_, _ = io.Copy(upstream, conn)
	}()
	go func() {
		defer conn.Close()
		defer upstream.Close()
		_, _ = io.Copy(conn, upstream)
	}()
}

func writeProxyPolicyError(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	switch {
	case errors.Is(err, netaddr.ErrMetadataBlocked):
		status = http.StatusForbidden
	case errors.Is(err, netaddr.ErrPrivateBlocked):
		status = http.StatusForbidden
	}
	http.Error(w, http.StatusText(status), status)
}

func proxyPortValid(port string) bool {
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535 && !strings.HasPrefix(port, "+")
}

func isHopHeader(name string) bool {
	switch strings.ToLower(name) {
	case "connection", "proxy-connection", "keep-alive", "proxy-authenticate", "proxy-authorization", "te", "trailer", "transfer-encoding", "upgrade":
		return true
	}
	return false
}
