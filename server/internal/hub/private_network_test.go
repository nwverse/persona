package hub

import (
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"
)

type networkAccessCase struct {
	name, method, path, remote string
	tls                        bool
	status                     int
	code                       string
}

// In office network mode no route answers a public source, pairing and health included; the LAN, a trusted range
// (the VPN) and loopback reach the routes as before.
func TestPrivateNetworkOnlyRefusesPublicSources(t *testing.T) {
	for _, tc := range []networkAccessCase{
		{"public api", "GET", "/api/v1/machines", "198.51.100.1:1", false, 403, codePrivateNetworkOnly},
		{"public api over TLS", "GET", "/api/v1/machines", "198.51.100.1:1", true, 403, codePrivateNetworkOnly},
		{"public health", "GET", "/api/v1/health", "198.51.100.1:1", true, 403, codePrivateNetworkOnly},
		{"public ws", "GET", "/api/v1/ws?token=x", "198.51.100.1:1", true, 403, codePrivateNetworkOnly},
		{"public page", "GET", "/", "198.51.100.1:1", true, 403, codePrivateNetworkOnly},
		{"public global IPv6", "GET", "/api/v1/machines", "[2001:db8::5]:1", true, 403, codePrivateNetworkOnly},
		{"LAN api", "GET", "/api/v1/machines", "[fd00::5]:1", false, 200, ""},
		{"VPN range", "GET", "/api/v1/machines", "192.0.2.1:1", true, 200, ""},
		{"loopback api", "GET", "/api/v1/machines", "127.0.0.1:1", false, 200, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHub(t)
			h.cfg.Security = SecurityConfig{TrustedCIDRs: []string{"192.0.2.0/24"}, PrivateNetworkOnly: true}
			requireCode(t, securityRequestHost(h, tc.method, tc.path, h.cfg.Token, tc.remote, "hub.example:18660", tc.tls), tc.status, tc.code)
		})
	}
}

// Off (the default), a public source reaches the same gates as before: TLS with a device token is not refused here.
func TestPrivateNetworkOnlyOff(t *testing.T) {
	h := newTestHub(t)
	r := securityRequestHost(h, "GET", "/api/v1/health", "", "198.51.100.1:1", "hub.example:18660", true)
	if r.Code == 403 && strings.Contains(r.Body.String(), codePrivateNetworkOnly) {
		t.Fatalf("refused with the switch off: %d %s", r.Code, r.Body)
	}
}

// The build's own update source (the publisher's) is not used in office network mode; hub.json's update.url is.
func TestPrivateNetworkOnlyUpdateSource(t *testing.T) {
	h := newTestHub(t)
	h.build.UpdateURL = "https://dl.example.com/dl"
	h.cfg.Security.PrivateNetworkOnly = true
	if s := h.updateSource(); s.URL != "" {
		t.Fatalf("build source used: %+v", s)
	}
	if url, _ := h.nodePackages(); url != "" {
		t.Fatalf("node packages from the build source: %q", url)
	}
	h.cfg.Update.URL = "file:///opt/persona-mirror"
	if s := h.updateSource(); s.URL != "file:///opt/persona-mirror" || s.From != updateFromConfig {
		t.Fatalf("hub.json source: %+v", s)
	}
}

// Global IPv6 addresses are not handed out unless asked for; LAN ones are.
func TestPrivateNetworkOnlyAdvertisesNoGlobalIPv6(t *testing.T) {
	cfg := defaultConfig()
	cfg.PublicURL = ""
	cfg.Listen = ":18660"
	cfg.Security.PrivateNetworkOnly = true
	up := net.FlagUp
	addrs := []localAddress{{Addr: netip.MustParseAddr("2a01:4f8::5"), Interface: "en0", Flags: up},
		{Addr: netip.MustParseAddr("fd00::5"), Interface: "en0", Flags: up}}
	lan := false
	for _, e := range collectEndpoints(cfg, 0, addrs, time.Now()) {
		if e.Kind == "ipv6" {
			t.Fatalf("global IPv6 advertised: %+v", e)
		}
		lan = lan || e.Kind == "lan"
	}
	if !lan {
		t.Fatal("the LAN address is not advertised")
	}
	cfg.Security.PrivateNetworkOnly = false
	if got := collectEndpoints(cfg, 0, addrs, time.Now()); len(got) != 2 {
		t.Fatalf("switch off: %+v", got)
	}
}
