package hub

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"time"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/proxyproto"
)

// proxyListener wraps both inherited and freshly opened listeners according to the configured policy.
func (h *Hub) proxyListener(ln net.Listener, on func(*httpauth.ProxyProtocolPolicy) bool) net.Listener {
	p := h.public.proxy
	if p == nil || !on(p) {
		return ln
	}
	return &proxyproto.Listener{Listener: ln, Trusted: p.From(), RejectLocal: p.IsPublic(), Report: h.proxyReport}
}

type publicProxyKey struct{}

// publicProxyConnContext identifies the wrapper without reading a header on the accept loop.
func publicProxyConnContext(ctx context.Context, conn net.Conn) context.Context {
	if tlsConn, ok := conn.(*tls.Conn); ok {
		conn = tlsConn.NetConn()
	}
	if _, ok := conn.(*proxyproto.Conn); ok {
		return context.WithValue(ctx, publicProxyKey{}, true)
	}
	return ctx
}

func fromPublicProxy(r *http.Request) bool {
	public, _ := r.Context().Value(publicProxyKey{}).(bool)
	return public
}

// proxyLog aggregates repeated header failures per minute and reports a loopback origin once.
type proxyLog struct {
	everyMinute
	suppressed int
	loopback   bool
}

func (h *Hub) proxyReport(peer netip.AddrPort, header proxyproto.Header, err error) {
	l := &h.public.proxyLog
	l.Lock()
	defer l.Unlock()
	if err != nil {
		since := l.Next().Add(-time.Minute)
		if !l.AllowLocked(time.Now()) {
			l.suppressed++
			return
		}
		more := ""
		if l.suppressed > 0 {
			more = fmt.Sprintf(" (and %d more since %s)", l.suppressed, since.Format(time.TimeOnly))
		}
		l.suppressed = 0
		h.logf("proxy protocol: refused a connection from %s: %v; every connection from security.proxy_protocol.from must start with a PROXY header%s", peer.Addr(), err, more)
		return
	}
	if !header.Local && header.Source.Addr().Unmap().IsLoopback() && !l.loopback {
		// A loopback origin can mean an earlier proxy discarded the public address.
		l.loopback = true
		h.logf("proxy protocol: %s passed on a connection from loopback (%s); if it came from the internet, a proxy or tunnel before it does not pass the client's address on (docs/operations/network.md「PROXY protocol」)", peer.Addr(), header.Source.Addr())
	}
}
