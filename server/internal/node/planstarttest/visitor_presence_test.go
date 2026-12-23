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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// visitorPresence is a node started just now whose records, from days ago, name one visitor's session that can run commands,
// and a process on this computer the node cannot place, which asks for the owner's mail.
type visitorPresence struct {
	*visitorNodeHarness
	session string
	mu      sync.Mutex
	marked  []bool
}

func newVisitorPresence(t *testing.T, session string, state map[string]any, opts ...any) *visitorPresence {
	t.Helper()
	home, err := filepath.EvalSymlinks(visitorTestSockDir(t))
	if err != nil {
		t.Fatal(err)
	}
	record := map[string]any{"visitor": true, "visitor_open": true, "cwd": home, "started_at": time.Now().Add(-72 * time.Hour).UTC()}
	for k, v := range state {
		record[k] = v
	}
	raw, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	p := &visitorPresence{session: session}
	p.visitorNodeHarness = newVisitorNodeHarness(t, home, map[string]json.RawMessage{session: raw}, append([]any{node.WithComputerBootForTest(time.Time{})}, opts...)...)
	answer := p.peer.OnRequest
	p.peer.OnRequest = func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		if method != "mcp.call" {
			return answer(ctx, method, raw)
		}
		var q struct {
			Visitor bool `json:"visitor"`
		}
		_ = json.Unmarshal(raw, &q)
		p.mu.Lock()
		p.marked = append(p.marked, q.Visitor)
		p.mu.Unlock()
		return proto.TextResult("answered", false), nil
	}
	return p
}

// asks says whether the process's request is given a visitor's tools, waiting for what the node was just told to be so.
func (p *visitorPresence) asks(when string, visitor bool) {
	p.t.Helper()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for end := time.Now().Add(5 * time.Second); ; <-tick.C {
		p.mu.Lock()
		p.marked = nil
		p.mu.Unlock()
		conn, err := net.DialTimeout("unix", filepath.Join(p.sockDir, "n.sock"), 5*time.Second)
		if err != nil {
			p.t.Fatal(err)
		}
		_, _ = conn.Write([]byte(`{"kind":"mcp.call","name":"mail_list","args":{}}` + "\n"))
		_, _ = bufio.NewReader(conn).ReadBytes('\n')
		_ = conn.Close()
		p.mu.Lock()
		got := append([]bool{}, p.marked...)
		p.mu.Unlock()
		if len(got) == 1 && got[0] == visitor {
			return
		} else if time.Now().After(end) {
			p.t.Errorf("%s: asked the hub as a visitor's %v, want %v", when, got, visitor)
			return
		}
	}
}

// stays is asks for what must hold at once, and go on holding: nothing here was told anything that changes it.
func (p *visitorPresence) stays(when string, visitor bool) {
	p.t.Helper()
	for range 3 {
		p.asks(when, visitor)
	}
}

// readsKB says whether the process's personad kb search is answered.
func (p *visitorPresence) readsKB(when string, want bool) {
	p.t.Helper()
	conn, err := net.DialTimeout("unix", filepath.Join(p.sockDir, "n.sock"), 5*time.Second)
	if err != nil {
		p.t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_, _ = conn.Write([]byte(`{"kind":"kb.search","input":{"query":"q"}}` + "\n"))
	line, _ := bufio.NewReader(conn).ReadBytes('\n')
	var res struct {
		OK bool `json:"ok"`
	}
	if err := json.Unmarshal(line, &res); err != nil || res.OK != want {
		p.t.Errorf("%s: the knowledge base answered %s, want %v", when, line, want)
	}
}

func (p *visitorPresence) tell(method string) {
	p.t.Helper()
	_, _ = p.call(method, map[string]any{"session_id": p.session, "text": "hi"}) // refused or not: it was asked
}

const relayEnv = "PERSONA_TEST_RUNTIME_RELAY"

// Not a test: the process of a runtime, apart from the node's, that dialRuntime starts.
func TestRuntimeRelayProcess(t *testing.T) {
	path := os.Getenv(relayEnv)
	if path == "" {
		t.Skip("run by dialRuntime")
	}
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		_, _ = io.Copy(conn, os.Stdin)
		os.Exit(0)
	}()
	_, _ = io.Copy(os.Stdout, conn)
	os.Exit(0)
}

// dialRuntime is runtime extrt connected by a process of its own; leave ends that process.
func (p *visitorPresence) dialRuntime() (rt *rpc.Peer, leave func()) {
	p.t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestRuntimeRelayProcess$")
	cmd.Env = append(os.Environ(), relayEnv+"="+filepath.Join(p.sockDir, "r.sock"))
	in, err := cmd.StdinPipe()
	if err != nil {
		p.t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		p.t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() { end(cmd) })
	rt = rpc.New("extrt", in)
	rt.OnRequest = func(context.Context, string, json.RawMessage) (any, error) { return map[string]any{"ok": true}, nil }
	go func() { _ = rt.Serve(p.t.Context(), out) }()
	if err := rt.Call(p.t.Context(), "runtime.hello", map[string]any{"runtime": "extrt", "agent": "extrt", "version": "1.0.0", "protocol": 1,
		"caps": map[string]any{"start": true, "send": true}, "launchers": []any{map[string]any{"name": "extrt", "agent": "extrt"}}}, nil); err != nil {
		p.t.Fatal(err)
	}
	return rt, func() { end(cmd) }
}

func startedProcess(t *testing.T) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("sleep", "600")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { end(cmd) })
	return cmd
}

func end(cmd *exec.Cmd) {
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
}

// A visitor's session on a runtime counts from the node's start until something shows it over. That the runtime is away, has
// not listed its sessions yet, or says processes that are no longer there, too few or none, leaves it there, anywhere on the
// computer. While what the runtime says of its processes is so, the owner's other programs keep their tools however long the
// session stays; they have them back when the runtime closes it, the owner archives it, or what ran it ended.
func TestVisitorsSessionOnARuntimeIsThereUntilShownOver(t *testing.T) {
	const session = "ext-visitors-1"
	p := newVisitorPresence(t, session, map[string]any{"launcher": "extrt", "visitor_on": "extrt"})
	p.stays("the runtime is not connected yet", true)
	p.readsKB("beside a visitor's session", false)
	list := func(rt *rpc.Peer, status string) {
		_ = rt.Notify("runtime.sessions", map[string]any{"sessions": []any{map[string]any{"session_id": session, "cwd": p.home, "agent": "extrt", "status": status}}})
	}
	runBy := func(rt *rpc.Peer, pids ...int) {
		_ = rt.Notify("runtime.agent_pids", map[string]any{"pids": append([]int{}, pids...)})
	}
	rt, leave := p.dialRuntime()
	p.stays("the runtime has not listed its sessions yet", true)
	list(rt, "idle")
	p.stays("the runtime has not said what runs them", true)

	daemon, another := startedProcess(t), startedProcess(t)
	for _, said := range []struct {
		what    string
		pids    []int
		visitor bool
	}{
		{"its daemon", []int{daemon.Process.Pid}, false},
		{"none", nil, true},
		{"its two daemons", []int{daemon.Process.Pid, another.Process.Pid}, false},
		{"no process at all", []int{0, -1}, true},
		{"its daemon again", []int{daemon.Process.Pid}, false},
		{"its daemon and no process", []int{daemon.Process.Pid, 0}, true},
		{"its two daemons again", []int{daemon.Process.Pid, another.Process.Pid}, false},
	} {
		runBy(rt, said.pids...)
		p.asks("the runtime said it is run by "+said.what, said.visitor)
	}
	end(another)
	p.stays("one of its two daemons ended", true)
	runBy(rt, daemon.Process.Pid)
	p.asks("the runtime said so", false)
	end(daemon)
	p.stays("its daemon started again, as another process", true)
	runBy(rt, daemon.Process.Pid)
	p.stays("the runtime still names the one that ended", true)

	list(rt, "offline")
	p.asks("the runtime closed it", false)
	list(rt, "idle")
	p.asks("the runtime has it again", true)
	leave()
	p.stays("the runtime went away without saying what runs it", true)

	rt, leave = p.dialRuntime()
	list(rt, "idle")
	daemon = startedProcess(t)
	runBy(rt, daemon.Process.Pid)
	p.asks("the runtime is back and said what runs it", false)
	leave()
	p.asks("the runtime went away and its daemon runs on", true)
	p.tell("session.archive")
	p.asks("the owner archived it", false)
	p.tell("session.unarchive")
	p.asks("the owner took it back out", true)
	p.tell("session.archive")
	p.tell("session.send")
	p.asks("a message went to it since", true)
	end(daemon)
	p.asks("its daemon ended", false)

	rt, leave = p.dialRuntime()
	list(rt, "idle")
	p.asks("the runtime is back and has not said what runs it", true)
	_ = rt.Notify("runtime.agent_pids", map[string]any{"pids": []int{}, "own": true})
	p.asks("the runtime said it runs it itself", false)
	leave()
	p.asks("the runtime ended", false)
	p.readsKB("with no visitor's session", true)
}

// A visitor's session in a desktop app is told by the app's own processes, and where they do not show it, it is there: for
// days, with nothing said in it, and after the node started again.
func TestVisitorsAppSessionIsThereUntilShownOver(t *testing.T) {
	const session = "01a19a00-0000-7000-8000-0000000000d1"
	t.Run("claude", func(t *testing.T) {
		p := newVisitorPresence(t, session, map[string]any{"launcher": "claude-desktop"})
		p.stays("no process shows it", true)
		claude := startedProcess(t)
		dir := filepath.Join(p.home, ".claude", "sessions")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, fmt.Sprintf("%d.json", claude.Process.Pid))
		if err := os.WriteFile(file, fmt.Appendf(nil, `{"pid":%d,"sessionId":%q,"cwd":%q,"startedAt":%d,"entrypoint":"claude-desktop"}`,
			claude.Process.Pid, session, p.home, time.Now().UnixMilli()), 0o600); err != nil {
			t.Fatal(err)
		}
		p.stays("its process runs", true)
		end(claude)
		p.asks("its process ended", false)
		p.tell("session.send")
		p.asks("a message went to it since", true)
		p.tell("session.archive")
		p.asks("the owner archived it", false)
		transcript := filepath.Join(p.home, ".claude", "projects", strings.ReplaceAll(p.home, "/", "-"), session+".jsonl")
		if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(transcript, []byte(`{"type":"user"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		p.asks("its transcript went on since", true)
	})
	t.Run("the computer started again since", func(t *testing.T) {
		p := newVisitorPresence(t, session, map[string]any{"launcher": "claude-desktop"}, node.WithComputerBootForTest(time.Now().Add(-24*time.Hour)))
		p.stays("nothing from before runs", false)
	})
	t.Run("codex", func(t *testing.T) {
		var whole atomic.Bool
		p := newVisitorPresence(t, session, map[string]any{"launcher": "codex-app"}, node.WithCodexScanForTest(whole.Load))
		p.stays("the processes could not all be read", true)
		whole.Store(true)
		p.asks("no Codex has it open", false)
		whole.Store(false)
		p.tell("session.archive")
		p.asks("the owner archived it", false)
	})
}

// A visitor's session made by a start whose answer was lost is kept as theirs when its runtime lists it, so that it stays so
// once the start is held no longer: also by the node that began after the one that asked for the start, which never heard an
// answer. The owner's in another folder is not taken for it.
func TestVisitorsLostStartKeepsItsSession(t *testing.T) {
	for _, restarts := range []bool{false, true} {
		t.Run(map[bool]string{false: "no answer", true: "the node began again meanwhile"}[restarts], func(t *testing.T) {
			home, err := filepath.EvalSymlinks(visitorTestSockDir(t))
			if err != nil {
				t.Fatal(err)
			}
			p := &visitorPresence{visitorNodeHarness: newVisitorNodeHarness(t, home, nil)}
			rt, leave := p.dialRuntime()
			asked := make(chan struct{})
			rt.OnRequest = func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
				if method != "session.start" {
					return map[string]any{"ok": true}, nil
				}
				if close(asked); restarts {
					<-ctx.Done()
				}
				return nil, &rpc.Error{Code: "timeout", Message: "no answer", Data: json.RawMessage(`{"delivered":"unknown"}`)}
			}
			answered := make(chan error, 1)
			go func() {
				_, err := p.call("session.start", map[string]any{"cwd": p.cwd, "launcher": "extrt", "prompt": "hi", "session_id": "9e1a2b3c-4d5e-4f6a-8b9c-0d1e2f3a4b5c", "visitor": true})
				answered <- err
			}()
			<-asked
			if restarts {
				p.cancel()
				p.peer.Close(nil)
				leave()
			}
			if err := <-answered; err == nil {
				t.Fatal("the start was answered")
			}
			if restarts {
				p.visitorNodeHarness = newVisitorNodeHarness(t, home, nil)
				rt, _ = p.dialRuntime()
			}
			row := func(id, cwd string) map[string]any {
				return map[string]any{"session_id": id, "cwd": cwd, "agent": "extrt", "status": "idle"}
			}
			_ = rt.Notify("runtime.sessions", map[string]any{"sessions": []any{row("ext-elsewhere-1", p.home), row("ext-made-1", p.cwd)}})
			kept := func(id string) bool {
				p.visitorNodeHarness.mu.Lock()
				defer p.visitorNodeHarness.mu.Unlock()
				var st struct {
					Visitor bool `json:"visitor"`
				}
				_ = json.Unmarshal(p.savedStates[id], &st)
				return st.Visitor
			}
			tick := time.NewTicker(20 * time.Millisecond)
			defer tick.Stop()
			for end := time.Now().Add(5 * time.Second); !kept("ext-made-1"); <-tick.C {
				if time.Now().After(end) {
					t.Fatal("the session it made is not kept as the visitor's")
				}
			}
			if kept("ext-elsewhere-1") {
				t.Error("a session in another folder is kept as the visitor's")
			}
		})
	}
}
