package tools

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/nodecmd/localrpc"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/procinfo"
)

type hostID struct{ number int }

type workerFacts struct {
	active, closed []Worker[hostID]
	owners         map[string]*hostID
}

func (f *workerFacts) WorkerSnapshot(closed, active bool, _ func(int) (int, error)) []Worker[hostID] {
	var out []Worker[hostID]
	if active {
		out = append(out, f.active...)
	}
	if closed {
		out = append(out, f.closed...)
	}
	return out
}
func (f *workerFacts) SessionOwner(id string) (*hostID, bool) { h, ok := f.owners[id]; return h, ok }
func (f *workerFacts) AssistantIn([]int) *hostID              { return nil }
func (f *workerFacts) HostStatus(h *hostID) (int, bool) {
	if h == nil {
		return 0, false
	}
	return h.number, true
}

type sessionFacts struct{}

func (sessionFacts) Resolve(string, string) (bool, bool, string, []string, string) {
	return false, false, "", nil, ""
}
func (sessionFacts) RuntimeSupportsGuest(*hostID) bool { return false }
func (sessionFacts) RuntimeSessionID(string) bool      { return true }
func (sessionFacts) CanonicalSession(id string) string { return id }
func (sessionFacts) ReconnectingAgy([]int) bool        { return false }
func (sessionFacts) Carries(string) bool               { return true }

func newCallerFixture(f *workerFacts) Assistants[hostID] {
	return NewAssistants(new(nodeassistant.Owner), new(cursor.AssistantRootStore), false, f, sessionFacts{}, sessionFacts{}, nil, func(int) string { return "" })
}

func TestNearestWorkerStopsCLIAndMCP(t *testing.T) {
	host := &hostID{10}
	outer := NewWorker(host, 10, 20, osproc.ProcIdentity{}, "outer")
	inner := NewWorker(host, 10, 30, osproc.ProcIdentity{}, "inner")
	facts := &workerFacts{owners: map[string]*hostID{"outer": host, "inner": host}, active: []Worker[hostID]{inner, outer}}
	n := newCallerFixture(facts)
	parent := func(pid int) (int, error) { return map[int]int{40: 30, 30: 20, 20: 10, 10: 1}[pid], nil }
	check := func(want string) {
		t.Helper()
		if id, ok := n.AssistantOf(40, parent); id != want || ok != (want != "") {
			t.Fatalf("CLI got %q, %v, want %q", id, ok, want)
		}
		id, rt, ok := n.MCPAssistantOf(40, nil, parent, "outer")
		if id != want || ok != (want != "") || ok && rt != host || !ok && rt != nil {
			t.Fatalf("MCP got %q, %v, %v, want %q", id, rt, ok, want)
		}
	}
	check("inner")
	facts.owners["inner"] = &hostID{11}
	check("")
	delete(facts.owners, "inner")
	check("")
	facts.active = []Worker[hostID]{outer}
	facts.closed = []Worker[hostID]{inner}
	check("")
	facts.closed = nil
	check("outer")
}

// A caller is the assistant's when its process, or one of its ancestors, is an assistant process the node started.
func TestAssistantOf(t *testing.T) {
	n := newCallerFixture(&workerFacts{})
	process := func(s agentexec.ProcessStart) *nodeassistant.Process {
		return nodeassistant.NewProcess(s, agentexec.ProcessRun{}, modelswitch.Execution{}, nil)
	}
	n.processes.Register("s1", "", process(agentexec.ProcessStart{ID: "s1", Cmd: &exec.Cmd{Process: &os.Process{Pid: 100}}}))
	n.processes.Register("s2", "", process(agentexec.ProcessStart{ID: "s2"})) // not started yet
	parents := map[int]int{300: 200, 200: 100, 100: 1, 400: 1, 500: 500}
	parent := func(pid int) (int, error) {
		if p, ok := parents[pid]; ok {
			return p, nil
		}
		return 0, os.ErrNotExist
	}
	for _, c := range []struct {
		pid  int
		want string
	}{{300, "s1"}, {100, "s1"}, {400, ""}, {500, ""}, {999, ""}} {
		if got, ok := n.AssistantOf(c.pid, parent); got != c.want || ok != (c.want != "") {
			t.Errorf("pid %d: %q %v, want %q", c.pid, got, ok, c.want)
		}
	}
}

// The other end of the node's socket is known on the systems the node runs on, and so are its parents.
func TestPeerProcess(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no peer process here: every caller is refused")
	}
	ln, err := net.Listen("unix", filepath.Join(t.TempDir(), "s"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := net.Dial("unix", ln.Addr().String())
		if err == nil {
			defer c.Close()
			_, _ = c.Read(make([]byte, 1))
		}
	}()
	c, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if pid, err := localrpc.PeerPID(c); err != nil || pid != os.Getpid() {
		t.Fatalf("peer %d %v, want %d", pid, err, os.Getpid())
	}
	if pid, err := procinfo.Parent(os.Getpid()); err != nil || pid != os.Getppid() {
		t.Fatalf("parent %d %v, want %d", pid, err, os.Getppid())
	}
}
