package portscan

import (
	"encoding/binary"
	"net"
	"slices"
	"testing"
	"time"
)

// winTCP4Row is a MIB_TCPROW_OWNER_PID as Windows lays it out.
func winTCP4Row(state uint32, ip string, port uint16, pid uint32) []byte {
	r := make([]byte, winTCPRow4Size)
	binary.LittleEndian.PutUint32(r[0:], state)
	copy(r[4:8], net.ParseIP(ip).To4())
	binary.BigEndian.PutUint16(r[8:], port) // network order in the DWORD's low bytes
	binary.LittleEndian.PutUint32(r[20:], pid)
	return r
}

// winTCP6Row is a MIB_TCP6ROW_OWNER_PID as Windows lays it out.
func winTCP6Row(state uint32, ip string, scope uint32, port uint16, pid uint32) []byte {
	r := make([]byte, winTCPRow6Size)
	copy(r[0:16], net.ParseIP(ip).To16())
	binary.LittleEndian.PutUint32(r[16:], scope)
	binary.BigEndian.PutUint16(r[20:], port)
	binary.LittleEndian.PutUint32(r[48:], state)
	binary.LittleEndian.PutUint32(r[52:], pid)
	return r
}

func winTable(rows ...[]byte) []byte {
	b := binary.LittleEndian.AppendUint32(nil, uint32(len(rows)))
	for _, r := range rows {
		b = append(b, r...)
	}
	return b
}

// GetExtendedTcpTable's IPv4 rows: listening ones only, the port read in network order, the owner's pid.
func TestParseWinTCP4(t *testing.T) {
	b := winTable(
		winTCP4Row(winTCPListen, "127.0.0.1", 5173, 4242),
		winTCP4Row(winTCPListen, "0.0.0.0", 8000, 4300),
		winTCP4Row(5, "127.0.0.1", 50000, 4242), // ESTABLISHED
	)
	want := []Listener{{PID: 4242, Port: 5173, Addr: "127.0.0.1"}, {PID: 4300, Port: 8000, Addr: "0.0.0.0"}}
	if got := ParseWinTCP4(b); !slices.Equal(got, want) {
		t.Fatalf("ParseWinTCP4:\n got %+v\nwant %+v", got, want)
	}
}

// IPv6 rows: loopback, every address, a link-local one (its scope id dropped).
func TestParseWinTCP6(t *testing.T) {
	b := winTable(
		winTCP6Row(winTCPListen, "::1", 0, 3000, 4401),
		winTCP6Row(winTCPListen, "::", 0, 3000, 4401),
		winTCP6Row(winTCPListen, "fe80::1", 7, 9229, 4500),
	)
	want := []Listener{{PID: 4401, Port: 3000, Addr: "::1"}, {PID: 4401, Port: 3000, Addr: "::"}, {PID: 4500, Port: 9229, Addr: "fe80::1"}}
	if got := ParseWinTCP6(b); !slices.Equal(got, want) {
		t.Fatalf("ParseWinTCP6:\n got %+v\nwant %+v", got, want)
	}
}

// A table cut short (or empty) gives the whole rows it has, never a read past the end.
func TestParseWinTCPShort(t *testing.T) {
	b := winTable(winTCP4Row(winTCPListen, "127.0.0.1", 5173, 1), winTCP4Row(winTCPListen, "127.0.0.1", 5174, 2))
	if got := ParseWinTCP4(b[:len(b)-1]); len(got) != 1 || got[0].Port != 5173 {
		t.Fatalf("cut short: %+v", got)
	}
	if got := ParseWinTCP4(nil); got != nil {
		t.Fatalf("empty: %+v", got)
	}
	if got := ParseWinTCP6([]byte{9, 0, 0, 0}); got != nil {
		t.Fatalf("a count with no rows: %+v", got)
	}
}

// The process table from a snapshot: no terminals; a parent link only to a parent that started no later.
func TestWinProcTable(t *testing.T) {
	t0 := time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC)
	procs := WinProcTable([]WinEntry{
		{PID: 4, PPID: 0, Name: "System"},
		{PID: 900, PPID: 4, Name: "bash.exe", Start: t0},
		{PID: 950, PPID: 900, Name: "claude.exe", Start: t0.Add(time.Second)},
		{PID: 960, PPID: 950, Name: "node.exe", Start: t0.Add(2 * time.Second)},
		{PID: 970, PPID: 980, Name: "python.exe", Start: t0.Add(3 * time.Second)}, // 980 is newer: not its parent
		{PID: 980, PPID: 4, Name: "notepad.exe", Start: t0.Add(time.Hour)},
		{PID: 990, PPID: 900, Name: "svc.exe"}, // start unknown
		{PID: 0, PPID: 0, Name: "[System Process]"},
	})
	for pid, ppid := range map[int]int{950: 900, 960: 950, 970: 0, 990: 0, 0: 0, 4: 0} {
		if got := procs[pid].PPID; got != ppid {
			t.Errorf("parent of %d = %d, want %d", pid, got, ppid)
		}
	}
	for pid, p := range procs {
		if p.TTY != "" {
			t.Errorf("%d has a terminal %q", pid, p.TTY)
		}
	}
	if procs[960].Cmd != "node.exe" {
		t.Errorf("960 = %+v", procs[960])
	}
	got := Owned([]int{950}, procs)
	if !got[950] || !got[960] || got[970] || got[900] {
		t.Fatalf("owned = %v", got)
	}
}

// Git Bash breaks Windows' process tree: a dev server whose tree lost the agent is still the pane's
// when its environment names the pane, and only then.
func TestPaneListenersFindWhatTheTreeLost(t *testing.T) {
	roots := map[string][]int{"orca:t1:l1": {100, 101}, "w1:p1": {200}}
	all := []Listener{
		{PID: 101, Port: 3000, Addr: "127.0.0.1"},
		{PID: 300, Port: 5173, Addr: "127.0.0.1"},
		{PID: 300, Port: 5173, Addr: "::1"},
		{PID: 100, Port: 41000, Addr: "127.0.0.1"},
		{PID: 400, Port: 8080, Addr: "0.0.0.0"},
		{PID: 500, Port: 9000, Addr: "127.0.0.1"},
		{PID: 600, Port: 4000, Addr: "127.0.0.1"},
	}
	env := map[int][]string{100: {"orca:t1:l1"}, 300: {"orca:t1:l1"}, 400: {"orca:t9:l9"}, 600: {"w1:p1", "orca:t1:l1"}}
	asked := map[int]int{}
	panesOf := func(pid int) []string { asked[pid]++; return env[pid] }

	owners := map[int]string{101: "orca:t1:l1"}
	got := PaneListeners(all, owners, roots, panesOf)
	want := []Listener{all[0], all[1], all[2], all[6]}
	if !slices.Equal(got, want) {
		t.Errorf("listeners:\n got %+v\nwant %+v", got, want)
	}
	if owners[300] != "orca:t1:l1" || owners[600] != "w1:p1" {
		t.Errorf("owners = %v", owners)
	}
	for _, pid := range []int{100, 400, 500} {
		if _, ok := owners[pid]; ok {
			t.Errorf("%d counted for %s", pid, owners[pid])
		}
	}
	if asked[101] != 0 || asked[300] != 1 {
		t.Errorf("environment read %v; want none for an owned process and one per process", asked)
	}

	if got := PaneListeners(all, map[int]string{101: "orca:t1:l1"}, roots, nil); !slices.Equal(got, all[:1]) {
		t.Errorf("without a reader: %+v", got)
	}
}
