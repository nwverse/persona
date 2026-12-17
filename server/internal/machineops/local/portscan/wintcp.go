package portscan

import (
	"encoding/binary"
	"net"
	"time"
)

// Windows' process and TCP tables as the scan reads them (windows.go fetches them from the system).
// The decoding has no system calls in it, so it is tested on every platform.

// WinProcTable builds the process table from a snapshot. Windows keeps a process's parent pid after
// the parent has exited, and pids are reused: a parent link is kept only when the parent is known to
// have started no later than the child, so a process that got an exited parent's pid does not adopt its
// children. Windows has no controlling terminal: tty stays empty and what a pane owns follows the process
// tree alone.
func WinProcTable(entries []WinEntry) map[int]Proc {
	start := make(map[int]time.Time, len(entries))
	for _, e := range entries {
		start[e.PID] = e.Start
	}
	out := make(map[int]Proc, len(entries))
	for _, e := range entries {
		ppid := e.PPID
		if ps, ok := start[ppid]; ppid == e.PID || !ok || ps.IsZero() || e.Start.IsZero() || ps.After(e.Start) {
			ppid = 0
		}
		out[e.PID] = Proc{PPID: ppid, Cmd: e.Name}
	}
	return out
}

// WinEntry is one Toolhelp process entry with its creation time.
type WinEntry struct {
	PID, PPID int
	Name      string
	Start     time.Time
}

// The rows of GetExtendedTcpTable's TCP_TABLE_OWNER_PID_* tables: MIB_TCPROW_OWNER_PID (six DWORDs) and
// MIB_TCP6ROW_OWNER_PID (two 16-byte addresses, six DWORDs). Both tables are a DWORD count followed by the rows.
const (
	winTCPRow4Size = 24
	winTCPRow6Size = 56
	winTCPListen   = 2 // MIB_TCP_STATE_LISTEN
)

// ParseWinTCP4 reads a MIB_TCPTABLE_OWNER_PID: each row is state, local address, local port, remote address, remote
// port, owning pid. The address is in network order as it lies in memory, and so are the port's low two bytes.
func ParseWinTCP4(b []byte) []Listener {
	return parseWinTCP(b, winTCPRow4Size, func(r []byte) (state uint32, l Listener) {
		l = Listener{PID: int(binary.LittleEndian.Uint32(r[20:])), Port: int(r[8])<<8 | int(r[9]), Addr: net.IP(r[4:8]).String()}
		return binary.LittleEndian.Uint32(r[0:]), l
	})
}

// ParseWinTCP6 reads a MIB_TCP6TABLE_OWNER_PID: each row is local address (16 bytes), local scope id, local port,
// remote address, remote scope id, remote port, state, owning pid. The scope id is dropped: a link-local listener is
// dialed on loopback like any other.
func ParseWinTCP6(b []byte) []Listener {
	return parseWinTCP(b, winTCPRow6Size, func(r []byte) (state uint32, l Listener) {
		l = Listener{PID: int(binary.LittleEndian.Uint32(r[52:])), Port: int(r[20])<<8 | int(r[21]), Addr: net.IP(r[0:16]).String()}
		return binary.LittleEndian.Uint32(r[48:]), l
	})
}

// parseWinTCP reads a table's rows, keeping the listening ones; a count larger than the bytes given stops at the
// last whole row.
func parseWinTCP(b []byte, size int, row func([]byte) (uint32, Listener)) []Listener {
	if len(b) < 4 {
		return nil
	}
	n := int(binary.LittleEndian.Uint32(b))
	var ls []Listener
	for i := 0; i < n; i++ {
		off := 4 + i*size
		if off+size > len(b) {
			break
		}
		state, l := row(b[off : off+size])
		if state != winTCPListen || l.Port <= 0 {
			continue
		}
		ls = append(ls, l)
	}
	return ls
}

// PaneListeners are the listeners counted on Windows, of all of them: a process's that a root's tree owns
// (owners), and a process's whose environment names a pane being scanned (panesOf, the panes its engine
// variables name), which it adds to owners. Git Bash loses the tree; the pane's terminal environment is
// still there. A pane's agent itself stays out. panesOf is asked once per process, only for one that has a
// listener and no owner; nil asks nothing.
func PaneListeners(all []Listener, owners map[int]string, roots map[string][]int, panesOf func(pid int) []string) []Listener {
	var out []Listener
	asked := map[int]bool{}
	for _, l := range all {
		if _, ok := owners[l.PID]; !ok && !asked[l.PID] && panesOf != nil {
			asked[l.PID] = true
			for _, pane := range panesOf(l.PID) {
				if pids, ok := roots[pane]; ok && (len(pids) == 0 || pids[0] != l.PID) {
					owners[l.PID] = pane
					break
				}
			}
		}
		if _, ok := owners[l.PID]; ok {
			out = append(out, l)
		}
	}
	return out
}
