// Package portscan enumerates the processes and listening TCP sockets of the machine this process
// runs on. It is the standalone local core behind the node's port sweep: Linux reads /proc, macOS
// uses kern.proc sysctls plus lsof/ps, and Windows uses a Toolhelp snapshot and GetExtendedTcpTable.
//
// The package has no session or node state; callers own scheduling, caching and pane attribution.
//
//persona:layer application
package portscan

// Proc is one process: its parent and its controlling terminal ("" when none).
type Proc struct {
	PPID int
	TTY  string
	Cmd  string
}

// Listener is one listening TCP socket.
type Listener struct {
	PID  int
	Port int
	Addr string // what it is bound to: 127.0.0.1, 0.0.0.0, ::, ::1, a LAN address
	Cmd  string
}
