package testkit

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// ErrExternalHTTPBlocked is returned when a test attempts an HTTP request to a host off this machine
// while LocalHTTPOnly is active.
var ErrExternalHTTPBlocked = errors.New("external HTTP blocked in tests")

var ownInterfaceAddrs = sync.OnceValue(localInterfaceAddrs)

// LocalHTTPOnly restricts http.DefaultTransport so tests only reach hosts on this machine (loopback and
// addresses assigned to local network interfaces) and never send HTTP or HTTPS requests off-host,
// including through a developer's local HTTP_PROXY / HTTPS_PROXY.
//
// It keeps http.DefaultTransport as an *http.Transport so callers that type-assert or Clone it
// automatically inherit the DialContext and proxy-CONNECT guards. The returned function closes idle
// connections on the guarded transport and restores the previous http.DefaultTransport.
func LocalHTTPOnly() func() {
	prev := http.DefaultTransport
	base, ok := prev.(*http.Transport)
	if !ok || base == nil {
		base = &http.Transport{Proxy: http.ProxyFromEnvironment}
	}
	tr := base.Clone()

	origProxy := tr.Proxy
	tr.Proxy = func(req *http.Request) (*url.URL, error) {
		if req != nil && req.URL != nil {
			if host := req.URL.Hostname(); !isLocalHost(host) {
				return nil, blockedExternalHTTPError("tcp", host)
			}
		}
		if origProxy == nil {
			return nil, nil
		}
		return origProxy(req)
	}

	origDial := tr.DialContext
	if origDial == nil {
		origDial = (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	}
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if !strings.HasPrefix(network, "unix") {
			host := addr
			if h, _, err := net.SplitHostPort(addr); err == nil {
				host = h
			}
			if !isLocalHost(host) {
				return nil, blockedExternalHTTPError(network, host)
			}
		}
		return origDial(ctx, network, addr)
	}

	origConnectHeader := tr.GetProxyConnectHeader
	tr.GetProxyConnectHeader = func(ctx context.Context, proxyURL *url.URL, target string) (http.Header, error) {
		host := target
		if h, _, err := net.SplitHostPort(target); err == nil {
			host = h
		}
		if !isLocalHost(host) {
			return nil, blockedExternalHTTPError("tcp", host)
		}
		if origConnectHeader == nil {
			return nil, nil
		}
		return origConnectHeader(ctx, proxyURL, target)
	}

	http.DefaultTransport = tr
	return func() {
		tr.CloseIdleConnections()
		http.DefaultTransport = prev
	}
}

// AssertLocalHTTPOnly verifies that LocalHTTPOnly is active for the current test binary: an external
// HTTPS request fails locally with ErrExternalHTTPBlocked while a local httptest server succeeds.
func AssertLocalHTTPOnly(t testing.TB) {
	t.Helper()
	resp, err := (&http.Client{}).Get("https://api.example.com/v1/models")
	if resp != nil {
		resp.Body.Close()
	}
	if !errors.Is(err, ErrExternalHTTPBlocked) {
		t.Fatalf("external GET must be blocked locally, got err=%v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	resp, err = (&http.Client{}).Get(srv.URL)
	if err != nil {
		t.Fatalf("local httptest server failed: %v", err)
	}
	resp.Body.Close()
}

func blockedExternalHTTPError(network, host string) error {
	return &net.OpError{
		Op:  "dial",
		Net: network,
		Err: fmt.Errorf("%w: %s", ErrExternalHTTPBlocked, host),
	}
}

func isLocalHost(host string) bool {
	host = strings.TrimSpace(host)
	if host == "" {
		return false
	}
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	if strings.EqualFold(strings.TrimSuffix(host, "."), "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	addr = addr.Unmap().WithZone("")
	if addr.IsLoopback() {
		return true
	}
	_, ok := ownInterfaceAddrs()[addr]
	return ok
}

func localInterfaceAddrs() map[netip.Addr]struct{} {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	out := make(map[netip.Addr]struct{}, len(addrs))
	for _, a := range addrs {
		var ip net.IP
		switch v := a.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		if addr, ok := netip.AddrFromSlice(ip); ok {
			addr = addr.Unmap()
			if !addr.IsUnspecified() {
				out[addr] = struct{}{}
			}
		}
	}
	return out
}
