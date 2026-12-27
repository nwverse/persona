package portscan

import (
	"context"
	"errors"
	"net"
	"runtime"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestPaneRootsReuse(t *testing.T) {
	procs := map[int]Proc{
		10: {ppid: 1, tty: "pts/1", cmd: "claude"},
		11: {ppid: 10, tty: "pts/1", cmd: "node"},
		12: {ppid: 10, tty: "pts/1", cmd: "python3"},
	}
	roots := NewPaneRoots([]int{10, 11, 12}, procs)
	kept, ok := roots.Reuse(procs)
	if !ok || !slices.Equal(kept.PIDs(), []int{10, 11, 12}) {
		t.Fatalf("unchanged reuse = %v, %v", kept.PIDs(), ok)
	}
	// Non-lead process exited: dropped while lead remains reusable.
	delete(procs, 11)
	kept, ok = roots.Reuse(procs)
	if !ok || !slices.Equal(kept.PIDs(), []int{10, 12}) {
		t.Fatalf("after non-lead exit = %v, %v", kept.PIDs(), ok)
	}
	// Non-lead process replaced by a reused pid: dropped.
	procs[12] = Proc{ppid: 1, tty: "pts/9", cmd: "other"}
	kept, ok = roots.Reuse(procs)
	if !ok || !slices.Equal(kept.PIDs(), []int{10}) {
		t.Fatalf("after reused pid = %v, %v", kept.PIDs(), ok)
	}
	// Lead process changed: entire entry invalidated.
	procs[10] = Proc{ppid: 1, tty: "pts/1", cmd: "bash"}
	if _, ok := roots.Reuse(procs); ok {
		t.Fatal("changed lead process should not be reusable")
	}
	if _, ok := (PaneRoots{}).Reuse(procs); ok {
		t.Fatal("empty PaneRoots should not be reusable")
	}
}

func TestScanListenersExcludesAgentBehindWrapper(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("non-Windows lsof callback path")
	}
	const (
		wrapper = 100
		agent   = 101
		server  = 102
	)
	for _, cmd := range []string{"agy", "codex", "traex", "omp", "claude", "2.1.330"} {
		procs := map[int]Proc{
			wrapper: {ppid: 1, cmd: "bwrap"},
			agent:   {ppid: wrapper, cmd: cmd},
			server:  {ppid: agent, cmd: "node"},
		}
		var asked []int
		lsof := func(_ context.Context, pids []int) ([]Listener, error) {
			asked = slices.Clone(pids)
			return []Listener{
				{pid: agent, port: 4100, addr: "127.0.0.1"},
				{pid: server, port: 5173, addr: "127.0.0.1"},
			}, nil
		}
		found, err := ScanListeners(context.Background(), procs, map[string][]int{"pane": {wrapper}}, nil, lsof)
		if err != nil {
			t.Fatalf("%s: %v", cmd, err)
		}
		if slices.Contains(asked, agent) {
			t.Errorf("%s: agent pid %d was included in lsof query %v", cmd, agent, asked)
		}
		ls := found["pane"]
		if len(ls) != 1 || ls[0].Port() != 5173 || ls[0].Cmd() != "node" {
			t.Errorf("%s: listeners = %+v, want only server port 5173 with fallback cmd node", cmd, ls)
		}
	}
}

func TestPortsKeyDeterministic(t *testing.T) {
	a := map[string][]proto.Port{
		"w1:p2": {{Port: 8000, PID: 2, Process: "python", Title: "API"}},
		"w1:p1": {{Port: 5173, PID: 1, Process: "node", Title: "Vite"}},
	}
	b := map[string][]proto.Port{
		"w1:p1": {{Port: 5173, PID: 1, Process: "node", Title: "Vite"}},
		"w1:p2": {{Port: 8000, PID: 2, Process: "python", Title: "API"}},
	}
	if PortsKey(a) != PortsKey(b) {
		t.Fatalf("PortsKey differs across map order:\n%s\nvs\n%s", PortsKey(a), PortsKey(b))
	}
	b["w1:p1"][0].Title = "Changed"
	if PortsKey(a) == PortsKey(b) {
		t.Fatal("PortsKey ignored title change")
	}
}

func TestSetDialerForTestRestoresPrevious(t *testing.T) {
	wantErr := errors.New("stubbed dial")
	_, restore := SetDialerForTest(func(context.Context, int, string) (net.Conn, error) {
		return nil, wantErr
	})
	defer restore()
	if _, err := DialPort(context.Background(), 3000, "127.0.0.1"); !errors.Is(err, wantErr) {
		t.Fatalf("DialPort = %v, want %v", err, wantErr)
	}
}
