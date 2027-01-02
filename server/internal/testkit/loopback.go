package testkit

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
)

// LoopbackOnly keeps a test process on this computer: for the rest of the run http.DefaultTransport, and every transport
// cloned from it, dials this computer's own addresses and nothing else. Call it from TestMain. A transport built from
// nothing and a child process are not covered.
//
// A test may store a provider at a vendor's real address to check how the address is read. Reading the provider list
// then starts a background GET /v1/models there, which the test neither waits for nor notices.
//
// The proxy variables go too: a proxy on this computer would carry such a request out again.
//
// liveEnv names the variables that turn on the package's live evals: a run that sets one means to call a real model,
// and keeps the network and its proxy.
func LoopbackOnly(liveEnv ...string) {
	for _, name := range liveEnv {
		if os.Getenv(name) != "" {
			return
		}
	}
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY"} {
		_ = os.Unsetenv(name)
		_ = os.Unsetenv(strings.ToLower(name))
	}
	t := http.DefaultTransport.(*http.Transport)
	dial := t.DialContext
	t.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if !ownAddr(addr) {
			return nil, fmt.Errorf("testkit: a test may not reach %s; use httptest or a fake transport", addr)
		}
		return dial(ctx, network, addr)
	}
}

// ownAddr reads addr as written, without a lookup: a name other than localhost is refused before DNS hears of it. An
// address of one of this computer's interfaces is its own too: the API proxy tests listen there, because Go never
// sends a loopback address through a proxy.
func ownAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	if strings.EqualFold(host, "localhost") || ip.IsLoopback() {
		return true
	}
	own, err := net.InterfaceAddrs()
	return err == nil && ip != nil && slices.ContainsFunc(own, func(a net.Addr) bool {
		n, ok := a.(*net.IPNet)
		return ok && n.IP.Equal(ip)
	})
}
