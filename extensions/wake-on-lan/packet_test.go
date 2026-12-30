package main

import (
	"bytes"
	"context"
	"net"
	"net/netip"
	"testing"
	"time"
)

func TestMagicPacket(t *testing.T) {
	m, err := parseMAC("02:00:5e:10:00:01")
	if err != nil {
		t.Fatal(err)
	}
	p := magicPacket(m)
	if len(p) != 102 || !bytes.Equal(p[:6], []byte{255, 255, 255, 255, 255, 255}) {
		t.Fatalf("length %d, start % x", len(p), p[:6])
	}
	for i := range 16 {
		if got := p[6+6*i : 12+6*i]; !bytes.Equal(got, []byte{0x02, 0x00, 0x5e, 0x10, 0x00, 0x01}) {
			t.Fatalf("copy %d of the address: % x", i, got)
		}
	}
}

func TestParseMAC(t *testing.T) {
	want := mac{0x02, 0x00, 0x5e, 0x10, 0x00, 0xaf}
	for _, s := range []string{"02:00:5e:10:00:af", "02-00-5E-10-00-AF", "02005e1000af", " 02:00:5e:10:00:af "} {
		if got, err := parseMAC(s); err != nil || got != want {
			t.Errorf("%q: %x, %v", s, got, err)
		}
	}
	for _, s := range []string{"", "02:00:5e:10:00", "02:00:5e:10:00:af:01", "02:00:5e:10:00:zz", "02:00-5e:10:00:af", "0:200:5e:10:00:af",
		"02.00.5e.10.00.af", "02:00:5e:10:00af0", "00:00:00:00:00:00", "ff:ff:ff:ff:ff:ff", "01:00:5e:00:00:01", "02:00:5e:10:00:01:02:03"} {
		if got, err := parseMAC(s); err == nil {
			t.Errorf("%q was taken as %x", s, got)
		}
	}
}

func TestBroadcastOf(t *testing.T) {
	for _, tc := range []struct{ prefix, want string }{
		{"192.168.1.0/24", "192.168.1.255"},
		{"10.0.4.0/22", "10.0.7.255"},
		{"10.0.0.0/8", "10.255.255.255"},
		{"172.16.0.0/12", "172.31.255.255"},
		{"192.168.1.8/30", "192.168.1.11"},
		{"192.168.1.8/31", ""},
		{"192.168.1.8/32", ""},
		{"0.0.0.0/0", ""},
		{"172.16.0.0/11", ""},  // reaches past the private range
		{"192.168.0.0/15", ""}, // the same, at its end
		{"203.0.113.0/24", ""}, // public
		{"127.0.0.0/8", ""},    // loopback
		{"169.254.0.0/16", ""}, // link-local
		{"224.0.0.0/24", ""},   // multicast
		{"fd00::/64", ""},
	} {
		got, ok := broadcastOf(netip.MustParsePrefix(tc.prefix))
		if ok != (tc.want != "") || ok && got.String() != tc.want {
			t.Errorf("%s: %v %v, want %q", tc.prefix, got, ok, tc.want)
		}
	}
	if _, ok := broadcastOf(netip.Prefix{}); ok {
		t.Error("the zero prefix has a broadcast address")
	}
}

func TestNetworkOf(t *testing.T) {
	const lan = net.FlagUp | net.FlagBroadcast
	addr := func(s string) net.Addr {
		ip, n, err := net.ParseCIDR(s)
		if err != nil {
			t.Fatal(err)
		}
		return &net.IPNet{IP: ip, Mask: n.Mask}
	}
	if n, ok := networkOf(net.Interface{Index: 7, Flags: lan}, addr("192.168.1.5/24")); !ok || n.index != 7 || n.local.String() != "192.168.1.5" || n.prefix.String() != "192.168.1.0/24" {
		t.Fatalf("%+v %v", n, ok)
	}
	for name, tc := range map[string]struct {
		flags net.Flags
		addr  net.Addr
	}{
		"down":          {net.FlagBroadcast, addr("192.168.1.5/24")},
		"no broadcast":  {net.FlagUp, addr("192.168.1.5/24")},
		"loopback":      {lan | net.FlagLoopback, addr("192.168.1.5/24")},
		"tunnel":        {lan | net.FlagPointToPoint, addr("10.0.0.5/24")},
		"public":        {lan, addr("203.0.113.5/24")},
		"IPv6":          {lan, addr("fd00::5/64")},
		"one address":   {lan, addr("10.0.0.5/32")},
		"not a network": {lan, &net.IPAddr{IP: net.IPv4(192, 168, 1, 5)}},
	} {
		if n, ok := networkOf(net.Interface{Index: 7, Flags: tc.flags}, tc.addr); ok {
			t.Errorf("%s: taken as %+v", name, n)
		}
	}
}

func TestReaches(t *testing.T) {
	n := testNetwork("192.168.1.5/24")
	if b, ok := n.reaches(netip.MustParseAddr("192.168.1.20")); !ok || b.String() != "192.168.1.255" {
		t.Fatalf("%v %v", b, ok)
	}
	for _, a := range []string{"192.168.2.20", "192.168.1.255", "192.168.1.0", "10.0.0.1"} {
		if b, ok := n.reaches(netip.MustParseAddr(a)); ok {
			t.Errorf("%s is reached by %v", a, b)
		}
	}
}

// The real socket, on loopback only.
func TestSendUDP(t *testing.T) {
	loopback := netip.MustParseAddr("127.0.0.1")
	conn, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(loopback, 0)))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	want := magicPacket(mac{2, 0, 0x5e, 0x10, 0, 1})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	to := conn.LocalAddr().(*net.UDPAddr).AddrPort()
	if err := sendUDP(ctx, network{local: loopback}, to, want); err == nil {
		t.Fatal("sent without an interface")
	}
	if err := sendUDP(ctx, network{index: 1 << 30, local: loopback}, to, want); err == nil {
		t.Fatal("sent from an interface that does not exist")
	}
	if err := sendUDP(ctx, network{index: loopbackIndex(t), local: loopback}, to, want); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 200)
	n, err := conn.Read(buf)
	if err != nil || !bytes.Equal(buf[:n], want) {
		t.Fatalf("received % x, %v", buf[:n], err)
	}
}

func loopbackIndex(t *testing.T) int {
	t.Helper()
	ifs, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range ifs {
		if i.Flags&net.FlagLoopback != 0 {
			return i.Index
		}
	}
	t.Skip("no loopback interface")
	return 0
}

func testNetwork(cidr string) network {
	p := netip.MustParsePrefix(cidr)
	return network{index: 1, local: p.Addr(), prefix: p.Masked()}
}
