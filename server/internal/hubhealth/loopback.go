package hubhealth

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"time"

	"github.com/nwverse/persona/server/internal/managerconf"
)

// Loopback GETs a path from the running hub with the master token where this machine's own commands call it
// (managerconf.CLIHubURL, from loopback: CLIDial): the address listen names when it is this machine's, else loopback,
// IPv4 and IPv6 in the order listen's family suggests. Never resolves a configured host or sends the token off this
// machine.
func Loopback(listen, token, port string) func(ctx context.Context, path string) (*http.Response, error) {
	transport := &http.Transport{Proxy: nil, DisableKeepAlives: true, DialContext: managerconf.CLIDial}
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	bases := []string{managerconf.CLIHubURL(listen)}
	if v4 := "http://" + net.JoinHostPort("127.0.0.1", port); bases[0] == v4 {
		bases = append(bases, "http://"+net.JoinHostPort("::1", port))
		host, _, _ := net.SplitHostPort(listen)
		if ip, err := netip.ParseAddr(host); err == nil && ip.Is6() {
			bases[0], bases[1] = bases[1], bases[0]
		}
	}
	return func(ctx context.Context, path string) (resp *http.Response, err error) {
		for _, base := range bases {
			req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
			if reqErr != nil {
				err = reqErr
				continue
			}
			req.Header = managerconf.CLIHubHeaders(req.URL.Path, token)
			if resp, err = client.Do(req); err == nil {
				return resp, nil
			}
		}
		return nil, err
	}
}
