package main

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/netip"
	"syscall"
	"time"
)

const (
	wakePort = 9 // the discard port, the usual one for Wake-on-LAN
	// A packet may be lost and nothing answers it, so each wake sends a few copies.
	wakeCopies = 3
	wakeGap    = 100 * time.Millisecond
)

// magicPacket is the Wake-on-LAN payload: six 0xff bytes, then the MAC address 16 times.
func magicPacket(m mac) []byte {
	return append(bytes.Repeat([]byte{0xff}, 6), bytes.Repeat(m[:], 16)...)
}

// network is one IPv4 network this computer is on.
type network struct {
	index  int // of its interface
	local  netip.Addr
	prefix netip.Prefix
}

// networkOf is the network of an interface's address. Only a private IPv4 network that is up, has a broadcast address
// and is not a tunnel counts.
func networkOf(i net.Interface, a net.Addr) (network, bool) {
	flags := i.Flags
	ipn, ok := a.(*net.IPNet)
	if !ok || flags&net.FlagUp == 0 || flags&net.FlagBroadcast == 0 || flags&(net.FlagLoopback|net.FlagPointToPoint) != 0 {
		return network{}, false
	}
	addr, ok := netip.AddrFromSlice(ipn.IP)
	addr = addr.Unmap()
	ones, bits := ipn.Mask.Size()
	if bits == 128 && ones >= 96 {
		ones -= 96
	}
	if !ok || !addr.Is4() || !addr.IsPrivate() {
		return network{}, false
	}
	n := network{index: i.Index, local: addr, prefix: netip.PrefixFrom(addr, ones).Masked()}
	_, ok = broadcastOf(n.prefix)
	return n, ok
}

// broadcastOf is the directed broadcast address of p. It refuses a prefix without one (/31, /32) and one wider than
// the private range it is in, so the packet never leaves private addresses.
func broadcastOf(p netip.Prefix) (netip.Addr, bool) {
	if !p.IsValid() || !p.Addr().Is4() || p.Bits() < 8 || p.Bits() > 30 {
		return netip.Addr{}, false
	}
	b := p.Masked().Addr().As4()
	for i := p.Bits(); i < 32; i++ {
		b[i/8] |= 1 << (7 - i%8)
	}
	last := netip.AddrFrom4(b)
	return last, p.Masked().Addr().IsPrivate() && last.IsPrivate()
}

// reaches is the broadcast address to wake addr by from n, when addr is a computer's address on n.
func (n network) reaches(addr netip.Addr) (netip.Addr, bool) {
	b, ok := broadcastOf(n.prefix)
	if !ok || !n.prefix.Contains(addr) || addr == b || addr == n.prefix.Addr() {
		return netip.Addr{}, false
	}
	return b, true
}

// localNetworks are the networks this computer is on now.
func localNetworks() ([]network, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []network
	for _, i := range ifs {
		addrs, err := i.Addrs()
		if err != nil {
			continue // the interface went away meanwhile
		}
		for _, a := range addrs {
			if n, ok := networkOf(i, a); ok {
				out = append(out, n)
			}
		}
	}
	return out, nil
}

// sendUDP sends payload once to to, out of the interface of from. The source address alone would leave the interface to
// the routing table, where a VPN may claim the same range. With a TTL of 1 no router passes the packet on, even if the
// network changed since to was computed.
func sendUDP(ctx context.Context, from network, to netip.AddrPort, payload []byte) error {
	if from.index <= 0 {
		return errors.New("no interface to send from")
	}
	lc := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
		var bound error
		err := c.Control(func(fd uintptr) {
			bound = errors.Join(bindInterface(int(fd), from.index), syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_TTL, 1))
		})
		return errors.Join(err, bound)
	}}
	conn, err := lc.ListenPacket(ctx, "udp4", netip.AddrPortFrom(from.local, 0).String())
	if err != nil {
		return err
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetWriteDeadline(deadline)
	}
	_, err = conn.WriteTo(payload, net.UDPAddrFromAddrPort(to))
	return err
}
