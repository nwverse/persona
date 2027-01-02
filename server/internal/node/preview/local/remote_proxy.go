package local

// The network guard of the remote URL browser (docs/web/preview.md "Remote URL browser"). The shared implementation
// lives in server/internal/browserhost; these wrappers keep the preview package's per-instance credential view and
// its tests beside the browser they guard.

import (
	"context"
	"net"
	"net/http"

	"github.com/nwverse/persona/server/internal/browserhost"
)

// remoteProxyAuth is the per-instance Basic credential the loopback proxy demands and the remote browser's tab
// answers through CDP Fetch.authRequired. It stays in memory: never in a command-line argument or a log line.
type remoteProxyAuth struct {
	user string
	pass string
}

// newRemoteProxyAuth makes a random per-proxy username and a 32-byte random password (hex encoded).
func newRemoteProxyAuth() (remoteProxyAuth, error) {
	a, err := browserhost.NewProxyAuth()
	if err != nil {
		return remoteProxyAuth{}, err
	}
	return remoteProxyAuth{user: a.Username(), pass: a.Password()}, nil
}

// authorized reports whether a Proxy-Authorization header carries this proxy's Basic credential, comparing both
// fields in constant time.
func (a remoteProxyAuth) authorized(header string) bool {
	return browserhost.ProxyHeaderAuthorized(a.user, a.pass, header)
}

// remoteProxy is one running loopback forwarding proxy.
type remoteProxy struct {
	allowPrivate bool
	auth         remoteProxyAuth
	inner        *browserhost.Proxy
}

// startRemoteProxy listens on 127.0.0.1:0 with the private-network policy fixed for this browser instance and a
// fresh random credential that every local client must present.
func startRemoteProxy(allowPrivate bool) (*remoteProxy, error) {
	inner, err := browserhost.StartProxy(allowPrivate)
	if err != nil {
		return nil, err
	}
	auth := inner.Auth()
	return &remoteProxy{
		allowPrivate: allowPrivate,
		auth:         remoteProxyAuth{user: auth.Username(), pass: auth.Password()},
		inner:        inner,
	}, nil
}

func (p *remoteProxy) addr() string { return p.inner.Addr() }

func (p *remoteProxy) close() {
	if p == nil || p.inner == nil {
		return
	}
	p.inner.Close()
}

func (p *remoteProxy) dialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	return p.inner.DialContext(ctx, network, addr)
}

func (p *remoteProxy) checkTarget(raw string) error {
	return p.inner.CheckTarget(raw)
}

func (p *remoteProxy) handle(w http.ResponseWriter, r *http.Request) {
	p.inner.Handle(w, r)
}

func checkProxyDialAddr(address string, allowPrivate bool) error {
	return browserhost.CheckProxyDialAddr(address, allowPrivate)
}
