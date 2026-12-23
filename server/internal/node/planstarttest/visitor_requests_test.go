//go:build !windows

package planstarttest_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// These tests ask the node for tools from real processes, over its real sockets: each stands where a visitor's command, or
// a program of the owner's, would be in the process tree.

const (
	procCtlEnv    = "PERSONA_TEST_PROC_CTL"    // the socket a test's process is told what to do over
	procNameEnv   = "PERSONA_TEST_PROC_NAME"   // what the test calls it
	procParentEnv = "PERSONA_TEST_PROC_PARENT" // the shell that starts it and ends: it answers once that is not its parent
)

type procOrder struct {
	Do   string `json:"do"` // ask, start, orphan, dial
	Name string `json:"name,omitempty"`
	Sock string `json:"sock,omitempty"`
	Line string `json:"line,omitempty"`
}

// runTestProcess is a test's process: it does what its test says until the test ends.
func runTestProcess(ctl string) int {
	tick := time.NewTicker(5 * time.Millisecond) // nothing tells a process that its parent has ended
	defer tick.Stop()
	for parent := os.Getenv(procParentEnv); parent != "" && strconv.Itoa(os.Getppid()) == parent; {
		<-tick.C
	}
	conn, err := net.Dial("unix", ctl)
	if err != nil {
		return 1
	}
	fmt.Fprintf(conn, "%s %d\n", os.Getenv(procNameEnv), os.Getpid())
	in := bufio.NewScanner(conn)
	in.Buffer(nil, 1<<20)
	for in.Scan() {
		var o procOrder
		if json.Unmarshal(in.Bytes(), &o) != nil {
			return 1
		}
		answer := "ok"
		switch o.Do {
		case "ask":
			answer = askNode(o.Sock, o.Line)
		case "start", "orphan":
			cmd := exec.Command(os.Args[0])
			cmd.Env = append(os.Environ(), procNameEnv+"="+o.Name, procParentEnv+"=")
			if o.Do == "orphan" { // a shell starts it in the background and ends
				cmd = exec.Command("/bin/sh", "-c", procParentEnv+`=$$ "$0" &`, os.Args[0])
				cmd.Env = append(os.Environ(), procNameEnv+"="+o.Name)
			}
			if err := cmd.Start(); err != nil {
				answer = err.Error()
			}
			go func() { _ = cmd.Wait() }()
		case "dial": // the runtime's connection of this process, spoken for by the test
			rt, err := net.Dial("unix", o.Sock)
			if err != nil {
				answer = err.Error()
				break
			}
			relay, err := net.Dial("unix", ctl)
			if err != nil {
				return 1
			}
			fmt.Fprintf(relay, "%s relay\n", os.Getenv(procNameEnv))
			go func() { _, _ = io.Copy(rt, relay); _ = rt.Close() }()
			go func() { _, _ = io.Copy(relay, rt); _ = relay.Close() }()
		}
		b, _ := json.Marshal(answer)
		if _, err := conn.Write(append(b, '\n')); err != nil {
			return 1
		}
	}
	return 0
}

func askNode(sock, line string) string {
	conn, err := net.Dial("unix", sock)
	if err != nil {
		return err.Error()
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	_, _ = conn.Write([]byte(line + "\n"))
	reply, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return err.Error()
	}
	return reply
}

// testProcs are a test's processes, by name.
type testProcs struct {
	t    *testing.T
	ctl  string
	come sync.Map // name → chan net.Conn
}

type testProc struct {
	procs *testProcs
	name  string
	pid   int
	conn  net.Conn
	in    *bufio.Reader
}

func newTestProcs(t *testing.T) *testProcs {
	t.Helper()
	p := &testProcs{t: t, ctl: filepath.Join(visitorTestSockDir(t), "ctl")}
	ln, err := net.Listen("unix", p.ctl)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				line, err := readLine(conn)
				if err != nil {
					return
				}
				p.arrivals(line) <- conn
			}()
		}
	}()
	return p
}

// readLine reads conn's first line alone: what follows is the test's.
func readLine(conn net.Conn) (string, error) {
	var out []byte
	for b := make([]byte, 1); ; {
		if _, err := conn.Read(b); err != nil {
			return "", err
		} else if b[0] == '\n' {
			return string(out), nil
		}
		out = append(out, b[0])
	}
}

func (p *testProcs) arrivals(line string) chan net.Conn {
	name, what, _ := strings.Cut(line, " ")
	if what == "relay" {
		name += " relay"
	}
	c, _ := p.come.LoadOrStore(name, make(chan net.Conn, 4))
	if what != "relay" && what != "" {
		p.come.Store(name+" pid", what)
	}
	return c.(chan net.Conn)
}

func (p *testProcs) wait(name string) *testProc {
	p.t.Helper()
	select {
	case conn := <-p.arrivals(name):
		p.t.Cleanup(func() { _ = conn.Close() })
		pid, _ := p.come.Load(name + " pid")
		n, err := strconv.Atoi(pid.(string))
		if err != nil {
			p.t.Fatal(err)
		}
		return &testProc{procs: p, name: name, pid: n, conn: conn, in: bufio.NewReader(conn)}
	case <-time.After(20 * time.Second):
		p.t.Fatalf("process %s never came", name)
		return nil
	}
}

// env is what makes a command of this binary the process name.
func (p *testProcs) env(name string) []string {
	return []string{procCtlEnv + "=" + p.ctl, procNameEnv + "=" + name}
}

// start starts process name as the test's own child.
func (p *testProcs) start(name string) *testProc {
	p.t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), p.env(name)...)
	if err := cmd.Start(); err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return p.wait(name)
}

func (p *testProc) order(o procOrder) string {
	p.procs.t.Helper()
	b, _ := json.Marshal(o)
	if _, err := p.conn.Write(append(b, '\n')); err != nil {
		p.procs.t.Fatalf("%s: %v", p.name, err)
	}
	line, err := p.in.ReadString('\n')
	if err != nil {
		p.procs.t.Fatalf("%s: %v", p.name, err)
	}
	var answer string
	_ = json.Unmarshal([]byte(line), &answer)
	return answer
}

// child starts process name below p; orphan starts it so that its parent has ended.
func (p *testProc) child(name string) *testProc {
	p.procs.t.Helper()
	p.order(procOrder{Do: "start", Name: name})
	return p.procs.wait(name)
}

func (p *testProc) orphan(name string) *testProc {
	p.procs.t.Helper()
	p.order(procOrder{Do: "orphan", Name: name})
	return p.procs.wait(name)
}

// asClaude writes the file by which Claude Code says that p runs session.
func (p *testProc) asClaude(home, session string) {
	p.procs.t.Helper()
	dir := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		p.procs.t.Fatal(err)
	}
	_, start, _ := strings.Cut(procinfo.StartMark(p.pid), ":")
	b, _ := json.Marshal(map[string]any{"pid": p.pid, "sessionId": session, "procStart": start, "entrypoint": "cli", "kind": "interactive", "status": "busy"})
	if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(p.pid)+".json"), b, 0o600); err != nil {
		p.procs.t.Fatal(err)
	}
}

// toolHub is what the hub of h is asked for tools.
type toolHub struct {
	h     *visitorNodeHarness
	mu    sync.Mutex
	asked []map[string]any
}

func watchTools(h *visitorNodeHarness) *toolHub {
	w := &toolHub{h: h}
	inner := h.peer.OnRequest
	h.peer.OnRequest = func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		if method == "mcp.tools" || method == "mcp.call" {
			p := map[string]any{"method": method}
			_ = json.Unmarshal(raw, &p)
			w.mu.Lock()
			w.asked = append(w.asked, p)
			w.mu.Unlock()
		}
		if method == "mcp.call" {
			return proto.TextResult("the hub's answer", false), nil
		}
		return inner(ctx, method, raw)
	}
	return w
}

func (w *toolHub) took() []map[string]any {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := w.asked
	w.asked = nil
	return out
}

// calls asks for a tool from p, naming each session of named, and returns the sessions the hub was asked as,
// "refused" for a call it never heard of.
func (w *toolHub) calls(p *testProc, named ...string) (as []string) {
	p.procs.t.Helper()
	for _, session := range named {
		for _, assistant := range []bool{false, true} {
			w.took()
			line, _ := json.Marshal(map[string]any{"kind": "mcp.call", "name": "example_tool", "args": map[string]any{}, "session_id": session, "assistant": assistant})
			answer := p.order(procOrder{Do: "ask", Sock: filepath.Join(w.h.sockDir, "n.sock"), Line: string(line)})
			asked := w.took()
			switch {
			case len(asked) == 0 && strings.Contains(answer, `"is_error":true`):
				as = append(as, "refused")
			case len(asked) == 1:
				as = append(as, fmt.Sprint(asked[0]["session_id"]))
			default:
				p.procs.t.Fatalf("%s naming %q: asked %v, answered %s", p.name, session, asked, answer)
			}
		}
	}
	return as
}

// lists asks for the tools from p naming session, and returns the session the hub was asked as, "none" when it was not
// asked and no tool was listed.
func (w *toolHub) lists(p *testProc, session string) string {
	p.procs.t.Helper()
	w.took()
	line, _ := json.Marshal(map[string]any{"kind": "mcp.tools", "session_id": session})
	answer := p.order(procOrder{Do: "ask", Sock: filepath.Join(w.h.sockDir, "n.sock"), Line: string(line)})
	if asked := w.took(); len(asked) > 0 {
		return fmt.Sprint(asked[0]["session_id"])
	} else if strings.Contains(answer, `"tools":[]`) {
		return "none"
	}
	return "from before" // the node still has the list the hub gave for it
}

func all(as []string, want string) bool {
	return !slices.ContainsFunc(as, func(s string) bool { return s != want })
}

// piRuntime is a Pi runtime connected by process p.
func (w *toolHub) piRuntime(p *testProc, runtime string) (rt *rpc.Peer, leave func()) {
	t := p.procs.t
	t.Helper()
	if answer := p.order(procOrder{Do: "dial", Sock: filepath.Join(w.h.sockDir, "r.sock")}); answer != "ok" {
		t.Fatal(answer)
	}
	var conn net.Conn
	select {
	case conn = <-p.procs.arrivals(p.name + " relay"):
	case <-time.After(20 * time.Second):
		t.Fatalf("%s never dialled", p.name)
	}
	t.Cleanup(func() { _ = conn.Close() })
	rt = rpc.New(runtime, conn)
	rt.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": proto.Session{SessionID: piVisitor, Agent: "pi", Cwd: w.h.cwd, Status: proto.StatusOffline}}, nil
		}
		return map[string]bool{"ok": true}, nil
	}
	go func() { _ = rt.Serve(t.Context(), conn) }()
	companion := runtime == "pi-files"
	hello := map[string]any{"runtime": runtime, "agent": "pi", "name": "Pi", "version": "1.0.0", "protocol": 1,
		"caps": map[string]bool{"assistant": true, "send": true, "start": companion, "standing_memory": true}}
	if companion {
		hello["launchers"] = []map[string]string{{"name": "pi-web", "agent": "pi"}}
	}
	if err := rt.Call(t.Context(), "runtime.hello", hello, nil); err != nil {
		t.Fatal(err)
	}
	return rt, func() { _ = conn.Close() }
}

// runs lists ids as rt's sessions with status, and waits until the node has them so.
func (w *toolHub) runs(rt *rpc.Peer, status string, at time.Time, ids ...string) {
	t := w.h.t
	t.Helper()
	var rows []any
	for _, id := range ids {
		rows = append(rows, map[string]any{"session_id": id, "cwd": w.h.cwd, "agent": "pi", "status": status, "updated_at": at})
	}
	if err := rt.Notify("runtime.sessions", map[string]any{"sessions": rows}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the node lists the sessions", func() bool {
		raw, err := w.h.call("sessions.list", map[string]any{})
		var list struct {
			Sessions []proto.Session `json:"sessions"`
		}
		if err != nil || json.Unmarshal(raw, &list) != nil {
			return false
		}
		return !slices.ContainsFunc(ids, func(id string) bool {
			return !slices.ContainsFunc(list.Sessions, func(s proto.Session) bool { return s.SessionID == id && s.Status == status })
		})
	})
}

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for end := time.Now().Add(20 * time.Second); !ok(); <-tick.C {
		if time.Now().After(end) {
			t.Fatalf("not in time: %s", what)
		}
	}
}

const (
	piVisitor = "01a10000-0000-7000-8000-0000000000e1"
	piOther   = "01a10000-0000-7000-8000-0000000000e3" // another visitor's
	piOwners  = "01a10000-0000-7000-8000-0000000000e4"
	piMadeUp  = "01a10000-0000-7000-8000-0000000000e5"
)

// startPiVisitor starts a visitor's session on Pi through its companion, as the hub does, and sends it its first message.
func (w *toolHub) startPiVisitor(companion *testProc) {
	t := w.h.t
	t.Helper()
	w.piRuntime(companion, "pi-files")
	if _, err := w.h.call("session.start", map[string]any{"launcher": "pi-web", "visitor": true, "cwd": w.h.cwd, "session_id": "01a10000-0000-7000-8000-0000000000e2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.h.call("session.send", map[string]any{"session_id": piVisitor, "visitor": true, "text": "look at the project", "client_msg_id": "first"}); err != nil {
		t.Fatal(err)
	}
}

// A tool request from inside a visitor's session on Pi is that session's, whatever session it names: none, the owner's,
// another visitor's or one there is not. Where Pi runs several sessions in one process, nothing tells whose a command is,
// so it gets no tools unless it names the one visitor's session it can be of. That holds for a process whose parent has
// ended, while Pi's connection is gone and once it is back, and after the node restarted.
func TestRequestsFromAPiVisitorsSessionAreItsOwn(t *testing.T) {
	named := []string{"", piOwners, piOther, piMadeUp}
	for _, c := range []struct {
		runtime string
		runs    []string // the sessions its process runs
		as      string   // what a command that names another session is asked as
	}{{"pi-4242", []string{piVisitor}, piVisitor}, {"pi-web", []string{piVisitor, piOwners}, "refused"}} {
		t.Run(c.runtime, func(t *testing.T) {
			home, err := filepath.EvalSymlinks(visitorTestSockDir(t))
			if err != nil {
				t.Fatal(err)
			}
			states := map[string]json.RawMessage{piOwners: json.RawMessage(`{"launcher":"pi-web"}`), piOther: json.RawMessage(`{"visitor":true,"launcher":"claude"}`)}
			w, procs := watchTools(newVisitorNodeHarness(t, home, states)), newTestProcs(t)
			pi := procs.start("pi") // before there is a visitor's session, as pi-web is
			rt, leave := w.piRuntime(pi, c.runtime)
			w.startPiVisitor(procs.start("companion"))
			w.runs(rt, proto.StatusWorking, time.Now(), c.runs...)
			command := pi.child("command").child("its-child")
			orphan := pi.child("shell").orphan("orphan")
			list := map[string]string{"refused": "none"}[c.as]
			if list == "" {
				list = c.as
			}
			check := func(when string) {
				t.Helper()
				if as := w.calls(command, named...); !all(as, c.as) {
					t.Errorf("%s: a command of the visitor's asked as %q, want %s", when, as, c.as)
				}
				if as := w.calls(orphan, named...); !all(as, "refused") {
					t.Errorf("%s: a command whose parent ended asked as %q, want it refused", when, as)
				}
				for _, p := range []*testProc{command, orphan} {
					if as := w.calls(p, piVisitor); !all(as, piVisitor) {
						t.Errorf("%s: %s, naming its own session, asked as %q", when, p.name, as)
					}
				}
				if got := w.lists(command, piOwners); got != list {
					t.Errorf("%s: a command of the visitor's was listed the tools of %q, want %q", when, got, list)
				}
				if got := w.lists(orphan, piOwners); got != "none" {
					t.Errorf("%s: a command whose parent ended was listed the tools of %q", when, got)
				}
				for _, line := range []string{`{"kind":"kb.search","query":"plans"}`, `{"kind":"notify","title":"hello"}`} {
					w.took()
					answer := command.order(procOrder{Do: "ask", Sock: filepath.Join(w.h.sockDir, "n.sock"), Line: line})
					if !strings.Contains(answer, `"ok":false`) && !strings.Contains(answer, `"error"`) {
						t.Errorf("%s: %s of the visitor's was answered %s", when, line, answer)
					}
				}
			}
			check("while Pi works")
			w.runs(rt, proto.StatusIdle, time.Now(), c.runs...)
			check("once Pi is idle")
			// The owner's own session in the same process asks through Pi's connection, which names it.
			if slices.Contains(c.runs, piOwners) {
				w.took()
				var res proto.ToolResult
				if err := rt.Call(t.Context(), "mcp.call", map[string]any{"name": "example_tool", "session_id": piOwners}, &res); err != nil || res.IsError {
					t.Errorf("the owner's session on Pi: %v %+v", err, res)
				} else if asked := w.took(); len(asked) != 1 || asked[0]["session_id"] != piOwners {
					t.Errorf("the owner's session on Pi asked as %v", asked)
				}
			}
			for _, session := range []string{"", piMadeUp} {
				w.took()
				var res proto.ToolResult
				if err := rt.Call(t.Context(), "mcp.call", map[string]any{"name": "example_tool", "session_id": session}, &res); err != nil || !res.IsError || len(w.took()) > 0 {
					t.Errorf("Pi asking for no session it runs (%q) was answered %+v (%v)", session, res, err)
				}
			}
			leave()
			waitUntil(t, "Pi's connection is gone", func() bool {
				raw, _ := w.h.call("sessions.list", map[string]any{})
				return !strings.Contains(string(raw), `"status":"idle"`)
			})
			check("while Pi is not connected")
			rt, _ = w.piRuntime(pi, c.runtime)
			w.runs(rt, proto.StatusIdle, time.Now(), c.runs...)
			check("once Pi is connected again")
			// The node starts again with what it kept, and a new connection to the hub: Pi has not come back yet.
			w.h.mu.Lock()
			kept := map[string]json.RawMessage{}
			for id, st := range w.h.savedStates {
				kept[id] = st
			}
			w.h.mu.Unlock()
			w.h.close()
			w = watchTools(newVisitorNodeHarness(t, home, kept))
			check("after a restart, before Pi is back")
			rt, _ = w.piRuntime(pi, c.runtime)
			w.runs(rt, proto.StatusIdle, time.Now(), c.runs...)
			check("after a restart, with Pi back")
		})
	}
}

// The owner's own sessions and programs keep their tools while a visitor's session on Pi works: those that were there
// before it, and a Claude Code and a Pi of the owner's started since. So do programs of no session, started before the
// visitor's was at work or after, also once another process has the id of the one it was live in.
func TestTheOwnersRequestsStayTheirsBesideAPiVisitor(t *testing.T) {
	home, err := filepath.EvalSymlinks(visitorTestSockDir(t))
	if err != nil {
		t.Fatal(err)
	}
	const claude, codexOwners = "11111111-2222-4333-8444-555555555555", "019b0000-0000-7000-8000-000000000001"
	w, procs := watchTools(newVisitorNodeHarness(t, home, map[string]json.RawMessage{piOwners: json.RawMessage(`{"launcher":"pi"}`), claude: json.RawMessage(`{"launcher":"claude"}`)})), newTestProcs(t)
	terminal := procs.start("terminal") // open before the visitor's session, as the system tells a start: by the second
	before := terminal.child("before")
	waitUntil(t, "the terminal has been open for a while", func() bool {
		at, ok := procinfo.StartTime(before.pid)
		return !ok || time.Since(at) > 4*time.Second
	})
	pi := procs.start("pi")
	rt, leave := w.piRuntime(pi, "pi-4242")
	w.startPiVisitor(procs.start("companion"))
	w.runs(rt, proto.StatusWorking, time.Now(), piVisitor)
	own := func(p *testProc, named ...string) {
		t.Helper()
		var want []string
		for _, id := range named {
			want = append(want, id, id)
		}
		if as := w.calls(p, named...); !slices.Equal(as, want) {
			t.Errorf("%s of the owner's asked as %q, want %q", p.name, as, want)
		}
	}
	own(before, "", claude, codexOwners)
	owners := procs.start("claude")
	owners.asClaude(home, claude)
	own(owners.child("claude-child"), claude)
	other := terminal.child("shell").child("owners-pi")
	ort, _ := w.piRuntime(other, "pi-4343")
	w.runs(ort, proto.StatusWorking, time.Now(), piOwners)
	own(other.child("owners-pi-child"), "", piOwners)
	if res := callFrom(t, ort, piOwners); res.IsError {
		t.Errorf("the owner's Pi: %+v", res)
	}
	// Pi says when the visitor's session was last at work: what starts later is none of its.
	w.runs(rt, proto.StatusIdle, time.Now(), piVisitor)
	leave()
	w.h.close()
	kept := map[string]json.RawMessage{}
	for id, st := range w.h.savedStates {
		kept[id] = st
	}
	var st map[string]any
	if err := json.Unmarshal(kept[piVisitor], &st); err != nil {
		t.Fatal(err)
	}
	// Two hours on: the session was at work an hour ago, and the process it was live in has ended; another has its id.
	hours := func(n int) string { return time.Now().Add(time.Duration(-n) * time.Hour).Format(time.RFC3339Nano) }
	st["started_at"], st["visitor_run"] = hours(2), map[string]any{"from": hours(2), "seen": hours(1), "pid": before.pid, "start": "linux:1", "alone": true}
	kept[piVisitor], _ = json.Marshal(st)
	w = watchTools(newVisitorNodeHarness(t, home, kept))
	rt, _ = w.piRuntime(procs.start("pi-again"), "pi-web")
	w.runs(rt, proto.StatusIdle, time.Now().Add(-time.Hour), piVisitor)
	own(before, "", claude)
	own(procs.start("after"), "", claude)
}

// callFrom is rt's call of a tool for session, over its own connection.
func callFrom(t *testing.T, rt *rpc.Peer, session string) (res proto.ToolResult) {
	t.Helper()
	if err := rt.Call(t.Context(), "mcp.call", map[string]any{"name": "example_tool", "session_id": session}, &res); err != nil {
		t.Fatal(err)
	}
	return res
}

// What may have been started by a visitor's session on Pi, with nothing to tell, gets no tools: a program of no known
// session begun while that session was at work, and a Pi left behind by one of its commands, whatever session it runs.
func TestWhatAPiVisitorMayHaveStartedGetsNoTools(t *testing.T) {
	w, procs := watchTools(newVisitorNodeHarness(t, "", map[string]json.RawMessage{piOwners: json.RawMessage(`{"launcher":"pi"}`)})), newTestProcs(t)
	pi := procs.start("pi")
	rt, _ := w.piRuntime(pi, "pi-4242")
	w.startPiVisitor(procs.start("companion"))
	w.runs(rt, proto.StatusWorking, time.Now(), piVisitor)
	if as := w.calls(procs.start("during"), "", piOwners); !all(as, "refused") {
		t.Errorf("a program started meanwhile asked as %q", as)
	}
	left, _ := w.piRuntime(pi.child("shell").orphan("left-pi"), "pi-4444")
	w.runs(left, proto.StatusWorking, time.Now(), piMadeUp)
	if res := callFrom(t, left, piMadeUp); !res.IsError {
		t.Errorf("a Pi left behind: %+v", res)
	}
}

// A tool request from inside a visitor's session on Claude Code, in a conversation or a terminal, on Codex or on
// Antigravity is that session's as well, whatever session it names.
func TestRequestsFromAVisitorsSessionOnTheOtherLaunchersAreItsOwn(t *testing.T) {
	const given, owners = "9e1a2b3c-4d5e-4f6a-8b9c-0d1e2f3a4b5c", "11111111-2222-4333-8444-555555555555"
	named := []string{"", owners, piOther, piMadeUp}
	background := func(procs *testProcs, name string) string { // a shell line that starts the process beside the launcher's own
		return strings.Join(procs.env(name), " ") + " " + strconvQuote(os.Args[0]) + " </dev/null >/dev/null 2>&1 &\n"
	}
	states := func() map[string]json.RawMessage {
		return map[string]json.RawMessage{owners: json.RawMessage(`{"launcher":"claude"}`), piOther: json.RawMessage(`{"visitor":true,"launcher":"claude"}`)}
	}
	check := func(t *testing.T, w *toolHub, p *testProc, ids ...string) {
		t.Helper()
		for _, as := range w.calls(p, named...) {
			if !slices.Contains(append(ids, "refused"), as) {
				t.Errorf("a process of the visitor's session asked as %q, want %q or refused", as, ids)
			}
		}
		if got := w.lists(p, owners); !slices.Contains(append(ids, "none"), got) {
			t.Errorf("a process of the visitor's session was listed the tools of %q", got)
		}
	}
	home := func(t *testing.T) string {
		t.Helper()
		dir, err := filepath.EvalSymlinks(visitorTestSockDir(t))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, ".local", "bin"), 0o700); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	script := func(t *testing.T, home, name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(home, ".local", "bin", name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("claude conversation", func(t *testing.T) {
		dir := home(t)
		w, procs := watchTools(newVisitorNodeHarness(t, dir, states())), newTestProcs(t)
		script(t, dir, "claude", strings.Replace(fakeStreamingClaudeScript(w.h.logDir), "\nn=1\n", "\n"+background(procs, "in-claude")+"n=1\n", 1))
		if _, err := w.h.call("assistant.send", map[string]any{"cwd": filepath.Join(w.h.dir, "assistant"), "launcher": "claude", "text": "hi", "new_session_id": given, "visitor": true, "origin": "channel", "origin_known": true}); err != nil {
			t.Fatal(err)
		}
		check(t, w, procs.wait("in-claude"), given)
	})
	t.Run("claude in a terminal", func(t *testing.T) {
		dir, st := home(t), states()
		st[given] = json.RawMessage(`{"visitor":true,"launcher":"claude"}`)
		w, procs := watchTools(newVisitorNodeHarness(t, dir, st)), newTestProcs(t)
		claude := procs.start("claude")
		claude.asClaude(dir, given)
		p := claude.child("in-claude")
		if as := w.calls(p, named...); !all(as, given) {
			t.Errorf("a process of the visitor's Claude Code asked as %q", as)
		}
		check(t, w, p, given)
	})
	t.Run("codex", func(t *testing.T) {
		dir := home(t)
		t.Setenv("CODEX_HOME", filepath.Join(dir, ".codex"))
		t.Setenv("PERSONA_NODE_E2E_ALLOW_TEMP_CODEX_HOMES", "1")
		if err := os.MkdirAll(filepath.Join(dir, ".codex"), 0o700); err != nil {
			t.Fatal(err)
		}
		w, procs := watchTools(newVisitorNodeHarness(t, dir, states())), newTestProcs(t)
		script(t, dir, "codex", "#!/bin/sh\ncase \"$1\" in --version|-V) echo 'codex 0.1.0'; exit 0;; esac\n"+background(procs, "in-codex")+
			"PERSONA_FAKE_CODEX_SPACE_LOG="+strconvQuote(filepath.Join(dir, "codex.log"))+" exec "+strconvQuote(os.Args[0])+"\n")
		raw, err := w.h.call("assistant.send", map[string]any{"cwd": filepath.Join(w.h.dir, "assistant"), "launcher": "codex", "text": "hi", "new_session_id": given, "visitor": true, "origin": "channel", "origin_known": true})
		if err != nil {
			t.Fatal(err)
		}
		var reply struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &reply)
		check(t, w, procs.wait("in-codex"), given, reply.SessionID)
	})
	t.Run("agy", func(t *testing.T) {
		dir := home(t)
		procs := newTestProcs(t)
		t.Setenv(fakeAgyWorkerEnv, strings.Join(procs.env("in-agy"), "\n"))
		plantFakeAgy(t, dir)
		w := watchTools(newVisitorNodeHarness(t, dir, states()))
		waitUntil(t, "the agy companion is there", func() bool {
			raw, _ := w.h.call("launchers.list", map[string]any{})
			return strings.Contains(string(raw), `"guest_isolation":true`)
		})
		raw, err := w.h.call("assistant.send", map[string]any{"cwd": filepath.Join(w.h.dir, "assistant"), "launcher": "agy", "text": "hi", "new_session_id": given, "visitor": true, "visitor_bind": "conversation", "origin_known": true})
		if err != nil {
			t.Fatal(err)
		}
		var reply struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &reply)
		check(t, w, procs.wait("in-agy"), given, reply.SessionID)
	})
}
