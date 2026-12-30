package main

import (
	"encoding/binary"
	"syscall"
)

// bindInterface keeps what fd sends on one interface. IP_UNICAST_IF covers directed broadcasts as well and, unlike
// SO_BINDTODEVICE on older kernels, needs no privilege. It takes the index in network byte order.
func bindInterface(fd, index int) error {
	const ipUnicastIF = 50 // not in package syscall
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], uint32(index))
	return syscall.SetsockoptInt(fd, syscall.IPPROTO_IP, ipUnicastIF, int(int32(binary.NativeEndian.Uint32(b[:]))))
}
