package main

import "syscall"

// bindInterface keeps what fd sends on one interface.
func bindInterface(fd, index int) error {
	return syscall.SetsockoptInt(fd, syscall.IPPROTO_IP, syscall.IP_BOUND_IF, index)
}
