//go:build !linux && !windows

package herdr

import "net"

func (c *Client) recordPeerPID(net.Conn) {}
