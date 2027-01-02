//go:build windows

package herdr

import (
	"net"

	"golang.org/x/sys/windows"
)

// recordPeerPID records the server process PID and creation time from the
// connected named pipe handle so Windows clients can identify server restarts
// even though c.Socket is a logical path rather than an on-disk socket file.
// Any failure clears cached peer identity so a restarted server never inherits
// an earlier instance's ServerID.
func (c *Client) recordPeerPID(conn net.Conn) {
	f, ok := conn.(interface{ Fd() uintptr })
	if !ok {
		c.clearPeerIdentity()
		return
	}
	fd := f.Fd()
	if fd == 0 || fd == uintptr(windows.InvalidHandle) {
		c.clearPeerIdentity()
		return
	}
	var pid uint32
	if err := windows.GetNamedPipeServerProcessId(windows.Handle(fd), &pid); err != nil || pid == 0 {
		c.clearPeerIdentity()
		return
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		c.applyPeerIdentity(pid, 0, true)
		return
	}
	defer windows.CloseHandle(h)
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &created, &exited, &kernel, &user); err != nil {
		c.applyPeerIdentity(pid, 0, true)
		return
	}
	c.applyPeerIdentity(pid, created.Nanoseconds(), true)
}
