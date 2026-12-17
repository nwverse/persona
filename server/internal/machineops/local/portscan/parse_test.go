package portscan_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/machineops/local/portscan"
)

const lsofOut = `p4242
cnode
f23
n[::1]:5173
p4300
cPython
f3
n*:8000
p4401
cnext-server (v15.2.0)
f20
n*:3000
f21
n[::]:3000
`

func TestParseLsof(t *testing.T) {
	got := portscan.ParseLsof(lsofOut)
	want := []portscan.Listener{
		{PID: 4242, Port: 5173, Addr: "::1", Cmd: "node"},
		{PID: 4300, Port: 8000, Addr: "*", Cmd: "Python"},
		{PID: 4401, Port: 3000, Addr: "*", Cmd: "next-server (v15.2.0)"},
		{PID: 4401, Port: 3000, Addr: "::", Cmd: "next-server (v15.2.0)"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("ParseLsof:\n got %+v\nwant %+v", got, want)
	}
}

func TestParsePs(t *testing.T) {
	procs := portscan.ParsePs(`    1     0 ??       /sbin/launchd
  900     1 ttys003  -zsh
  950   900 ttys003  /Users/me/.local/bin/claude
  960   950 ttys003  /opt/homebrew/bin/node
  970     1 ttys003  /usr/bin/python3
  980     1 ??       /usr/libexec/some daemon
`)
	if p := procs[960]; p.PPID != 950 || p.TTY != "ttys003" || p.Cmd != "node" {
		t.Fatalf("960 = %+v", p)
	}
	if procs[1].TTY != "" || procs[980].Cmd != "some daemon" {
		t.Fatalf("launchd %+v, daemon %+v", procs[1], procs[980])
	}
}

func TestParseProcStatBytes(t *testing.T) {
	for _, tc := range []struct {
		line string
		want portscan.Proc
		ok   bool
	}{
		{"4242 (node) S 4200 4242 4100 34817 4242 4194304\n", portscan.Proc{PPID: 4200, TTY: "34817", Cmd: "node"}, true},
		{"7 (my server) R 1 7 7 0 -1\n", portscan.Proc{PPID: 1, Cmd: "my server"}, true},
		{"8 (a) S 1 (b) S 2 8 8 34818 -1", portscan.Proc{PPID: 2, TTY: "34818", Cmd: "a) S 1 (b"}, true},
		{"9 ((sd-pam)) S 1 9 9 0 -1", portscan.Proc{PPID: 1, Cmd: "(sd-pam)"}, true},
		{"10 () Z 3 10 10 0", portscan.Proc{PPID: 3, Cmd: ""}, true},
		{"11 (tab\tname)\tS\t5\t11 11  \t34816\n", portscan.Proc{PPID: 5, TTY: "34816", Cmd: "tab\tname"}, true},
		{"12 (x)S 6 12 12 00", portscan.Proc{PPID: 6, TTY: "00", Cmd: "x"}, true},
		{"13 (x) S +6 13 13 0 -1 extra fields 1 2 3 4 5 6 7 8 9", portscan.Proc{PPID: 6, Cmd: "x"}, true},
		{"14 (x) S 6 14 14", portscan.Proc{}, false},
		{"15 (x) S 6 15 15 \n", portscan.Proc{}, false},
		{"16 (x) S notapid 16 16 0", portscan.Proc{}, false},
		{"17 (unterminated S 1 17 17 0", portscan.Proc{}, false},
		{"18 x) S 1 18 18 0", portscan.Proc{}, false},
		{"19 )x( S 1 19 19 0", portscan.Proc{}, false},
		{"", portscan.Proc{}, false},
	} {
		ppid, tty, cmd, ok := portscan.ParseProcStat([]byte(tc.line))
		got := portscan.Proc{PPID: ppid, TTY: tty, Cmd: cmd}
		if got != tc.want || ok != tc.ok {
			t.Errorf("ParseProcStat(%q) = %+v %v, want %+v %v", tc.line, got, ok, tc.want, tc.ok)
		}
	}
}

func TestParseProcNet(t *testing.T) {
	tcp := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:1435 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 111 1 0000000000000000 100 0 0 10 0
   1: 00000000:1F40 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 222 1 0000000000000000 100 0 0 10 0
   2: 0100007F:1435 0100007F:C350 01 00000000:00000000 00:00000000 00000000  1000        0 333 1 0000000000000000 20 4 30 10 -1
`
	tcp6 := `  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000000000000000000001000000:0BB8 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 444 1 0000000000000000 100 0 0 10 0
   1: 00000000000000000000000000000000:0BB8 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 555 1 0000000000000000 100 0 0 10 0
   2: 0000000000000000FFFF00000100007F:22B8 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 666 1 0000000000000000 100 0 0 10 0
`
	got := portscan.ParseProcNet(tcp)
	if len(got) != 2 || got[111] != (portscan.Listener{Port: 5173, Addr: "127.0.0.1"}) || got[222] != (portscan.Listener{Port: 8000, Addr: "0.0.0.0"}) {
		t.Fatalf("tcp = %+v", got)
	}
	got6 := portscan.ParseProcNet(tcp6)
	if got6[444] != (portscan.Listener{Port: 3000, Addr: "::1"}) || got6[555] != (portscan.Listener{Port: 3000, Addr: "::"}) ||
		got6[666] != (portscan.Listener{Port: 8888, Addr: "127.0.0.1"}) {
		t.Fatalf("tcp6 = %+v", got6)
	}
}

func TestProcfsListenersFake(t *testing.T) {
	root := t.TempDir()
	write := func(p, s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, p), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("net/tcp", "header\n   0: 0100007F:1435 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 111 1 0 100 0 0 10 0\n")
	write("net/tcp6", "header\n")
	if err := os.MkdirAll(filepath.Join(root, "42", "fd"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("socket:[111]", filepath.Join(root, "42", "fd", "20")); err != nil {
		t.Skip("symlinks unsupported:", err)
	}
	_ = os.Symlink("socket:[999]", filepath.Join(root, "42", "fd", "21"))
	_ = os.Symlink("/dev/null", filepath.Join(root, "42", "fd", "0"))
	got := portscan.ProcfsListeners(root, []int{42, 43})
	if len(got) != 1 || got[0] != (portscan.Listener{PID: 42, Port: 5173, Addr: "127.0.0.1"}) {
		t.Fatalf("ProcfsListeners = %+v", got)
	}
}

func TestOwned(t *testing.T) {
	procs := map[int]portscan.Proc{
		1:   {PPID: 0},
		900: {PPID: 1, TTY: "ttys003"},
		950: {PPID: 900, TTY: "ttys003"},
		955: {PPID: 950},
		960: {PPID: 955},
		961: {PPID: 960},
		970: {PPID: 1, TTY: "ttys003"},
		980: {PPID: 1, TTY: "ttys004"},
		990: {PPID: 1},
	}
	got := portscan.Owned([]int{950}, procs)
	for _, pid := range []int{950, 955, 960, 961, 970, 900} {
		if !got[pid] {
			t.Errorf("%d should be the agent's", pid)
		}
	}
	for _, pid := range []int{1, 980, 990} {
		if got[pid] {
			t.Errorf("%d is not the agent's", pid)
		}
	}
}
