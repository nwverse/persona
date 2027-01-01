package httpauth

import (
	"net/netip"
	"testing"
	"time"
)

func TestAdminScopeAddresses(t *testing.T) {
	inContainer := false
	var gateways []netip.Addr
	scope := NewScopeDecider(ScopeDeps{
		Prefixes: func() []InterfacePrefix {
			return []InterfacePrefix{
				{Prefix: netip.MustParsePrefix(ip4(192, 168, 1, 0) + "/24")},
				{Prefix: netip.MustParsePrefix("2001:db8:1::/64")},
				{Prefix: netip.MustParsePrefix("2001:db8:9::/64"), VPN: true},
			}
		},
		Container: func() bool { return inContainer },
		Gateways:  func() []netip.Addr { return gateways },
		Now:       time.Now,
	})
	lan := AdminScope{Access: AccessLAN, Trusted: []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10")}}
	cases := []struct {
		scope AdminScope
		ip    string
		want  bool
	}{
		{lan, "127.0.0.1", true},
		{lan, "::1", true},
		{lan, ip4(192, 168, 1, 20), true},  // same network
		{lan, ip4(192, 168, 2, 20), false}, // another private network: not this LAN
		{lan, ip4(10, 0, 0, 5), false},     // private, not on any of this machine's networks
		{lan, "fe80::1", true},             // link-local is on-link by definition
		{lan, "2001:db8:1::42", true},      // global IPv6 on this machine's /64
		{lan, "2001:db8:9::42", false},     // a VPN's /64 does not count
		{lan, "203.0.113.9", false},        // the internet
		{lan, "100.100.1.1", true},         // security.trusted_cidrs
		{AdminScope{Access: AccessLoopback}, ip4(192, 168, 1, 20), false},
		{AdminScope{Access: AccessLoopback}, "127.0.0.1", true},
		{AdminScope{Access: AccessCIDRs, CIDRs: []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24")}}, "198.51.100.7", true},
		{AdminScope{Access: AccessCIDRs, CIDRs: []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24")}}, ip4(192, 168, 1, 20), false},
		{AdminScope{Access: AccessAny}, "203.0.113.9", false}, // over plaintext "any" is "lan"
		{AdminScope{Access: AccessAny}, ip4(192, 168, 1, 20), true},
	}
	for _, c := range cases {
		if got := scope.AddrInScope(c.scope, netip.MustParseAddr(c.ip)); got != c.want {
			t.Errorf("%s %s: %v, want %v", c.scope.Access, c.ip, got, c.want)
		}
	}
	// In a container the host's LAN is not visible: any private address counts, the internet still does not, and
	// neither does the container's gateway: docker-proxy relays everyone from there, the internet included.
	inContainer = true
	gateway := ip4(172, 18, 0, 1)
	gateways = []netip.Addr{netip.MustParseAddr(gateway), netip.MustParseAddr("fd00:1::1")}
	for ip, want := range map[string]bool{
		ip4(10, 0, 0, 5): true, ip4(172, 18, 0, 7): true, ip4(192, 168, 7, 7): true, "fe80::5": true, "fd00:1::7": true,
		"203.0.113.9": false, "2001:db8:1::42": false, gateway: false, "fd00:1::1": false, "127.0.0.1": true,
	} {
		if got := scope.AddrInScope(lan, netip.MustParseAddr(ip)); got != want {
			t.Errorf("container %s: %v, want %v", ip, got, want)
		}
	}
	// Only a deliberate choice lets the gateway in: security.trusted_cidrs, or admin.cidrs.
	trusting := AdminScope{Access: AccessLAN, Trusted: []netip.Prefix{netip.MustParsePrefix(gateway + "/32")}}
	listed := AdminScope{Access: AccessCIDRs, CIDRs: []netip.Prefix{netip.MustParsePrefix(gateway + "/32")}}
	if !scope.AddrInScope(trusting, netip.MustParseAddr(gateway)) || !scope.AddrInScope(listed, netip.MustParseAddr(gateway)) {
		t.Error("a gateway the user listed is still refused")
	}
	if scope.AddrInScope(AdminScope{Access: AccessAny}, netip.MustParseAddr(gateway)) {
		t.Error("any over plaintext lets the gateway in")
	}
}

func TestAdminScopeOverrideCannotFallBackToFile(t *testing.T) {
	for _, tc := range []struct{ file, env, want string }{
		{AccessAny, "invalid", AccessLoopback},
		{AccessAny, AccessLAN, AccessLAN},
		{AccessLoopback, AccessCIDRs, AccessCIDRs},
	} {
		a := New(Deps{File: AdminConfig{Access: tc.file}, Env: func() *AdminConfig { return &AdminConfig{Access: tc.env} }})
		if got := a.Scope(); !got.FromEnv || got.Access != tc.want {
			t.Errorf("file %q env %q: %+v", tc.file, tc.env, got)
		}
	}
}
