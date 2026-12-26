package netdiag_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/netdiag"
)

func TestProxyAddr(t *testing.T) {
	for raw, want := range map[string]string{
		"http://127.0.0.1:7890":     "127.0.0.1:7890",
		"127.0.0.1:7890":            "127.0.0.1:7890",
		"user:pw@proxy.example:808": "proxy.example:808",
		"http://[::1]:7890":         "[::1]:7890",
		"https://proxy.example":     "proxy.example:443",
		"http://proxy.example":      "proxy.example:80",
		"socks5h://proxy.example":   "proxy.example:1080",
		"ftp://proxy.example":       "",
		"":                          "",
	} {
		if got := netdiag.ProxyAddr(raw); got != want {
			t.Errorf("%q: %q, want %q", raw, got, want)
		}
	}
}
