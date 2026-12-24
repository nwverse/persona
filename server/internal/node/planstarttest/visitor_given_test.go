//go:build !windows

package planstarttest_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const givenVisitor, givenOwners = "01a20000-0000-7000-8000-0000000000a1", "01a20000-0000-7000-8000-0000000000a2"

// givenRuntime is a runtime that takes the id a start gives, as Hermes and Kiro do.
type givenRuntime struct {
	*rpc.Peer
	mu    sync.Mutex
	start func(p map[string]any) string // the id it answers with
	asked []string                      // "method session" of what it was asked but starts
	leave func()
}

func (r *givenRuntime) onStart(start func(p map[string]any) string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.start = start
}

func (r *givenRuntime) askedOf(session string) (methods []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, a := range r.asked {
		if method, id, _ := strings.Cut(a, " "); id == session {
			methods = append(methods, method)
		}
	}
	return methods
}

func (r *givenRuntime) tell(t *testing.T, event string, params any) {
	t.Helper()
	if err := r.Notify(event, params); err != nil {
		t.Fatal(err)
	}
}

func (w *toolHub) givenRuntime(p *testProc, runtime string, caps ...string) *givenRuntime {
	return w.givenRuntimeIn(p, runtime, 0, caps...)
}

// givenRuntimeIn is givenRuntime for one that says its sessions run below process agents (0: it does not say).
func (w *toolHub) givenRuntimeIn(p *testProc, runtime string, agents int, caps ...string) *givenRuntime {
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
	r := &givenRuntime{Peer: rpc.New(runtime, conn), leave: func() { _ = conn.Close() }}
	r.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		id, _ := p["session_id"].(string)
		r.mu.Lock()
		start := r.start
		if method != "session.start" {
			r.asked = append(r.asked, method+" "+id)
		}
		r.mu.Unlock()
		if method == "session.start" {
			return map[string]any{"session": proto.Session{SessionID: start(p), Cwd: w.h.cwd, Status: proto.StatusIdle}}, nil
		}
		return map[string]bool{"ok": true}, nil
	}
	go func() { _ = r.Serve(t.Context(), conn) }()
	can := map[string]bool{"assistant": runtime == "kiro", "send": true, "start": true, "close": runtime != "hermes"}
	for _, c := range caps {
		can[c] = true
	}
	hello := map[string]any{"runtime": runtime, "name": cmp.Or(proto.EngineNames[runtime], runtime), "version": "1.0.0", "protocol": 1, "launcher": runtime,
		"launchers": []map[string]any{{"name": runtime, "agent": runtime, "prompt_optional": true}}, "caps": can}
	if runtime == proto.EnginePaseo { // an engine, which the computer has to use
		if _, err := w.h.call("engine.use", map[string]any{"hosts": []string{"herdr", "paseo"}, "default": "herdr"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Call(t.Context(), "runtime.hello", hello, nil); err != nil {
		t.Fatal(err)
	}
	if agents > 0 {
		r.tell(t, "runtime.agents_pid", map[string]any{"pid": agents})
		_ = r.Call(t.Context(), "test.taken", nil, nil) // refused, after the node has taken it
	}
	return r
}

func givenStart(w *toolHub, runtime, id string) map[string]any {
	return map[string]any{"launcher": runtime, "visitor": true, "visitor_runtime": runtime,
		"cwd": w.h.cwd, "session_id": id, "prompt": "look at the project"}
}

// A visitor's session on Hermes or Kiro is theirs, with the process it runs in, before the runtime is asked for it: a tool
// request of its commands is its own from the first one on, whatever session it names, or is refused where nothing tells
// whose it is. That holds as long as the session's process runs, whatever its runtime says by then, and after the node
// restarted. The owner's sessions there, from before and from after it, and the owner's terminals keep their tools.
func TestAVisitorsSessionOnARuntimeThatTakesItsID(t *testing.T) {
	for _, runtime := range []string{"hermes", "kiro"} {
		t.Run(runtime, func(t *testing.T) {
			home := realHome(t)
			w, procs := watchTools(newVisitorNodeHarness(t, home, map[string]json.RawMessage{givenOwners: json.RawMessage(`{"launcher":"` + runtime + `"}`)})), newTestProcs(t)
			bridge, terminal := procs.start("bridge"), procs.start("terminal")
			rt := w.givenRuntime(bridge, runtime)
			theirs, owners := bridge.child("visitors-worker"), bridge.child("owners-worker")
			command, ownersCommand := theirs.child("visitors-command"), owners.child("owners-command")
			workers := func(pids map[string]int) {
				rt.tell(t, "runtime.session_pids", map[string]any{"pids": pids})
				_ = rt.Call(t.Context(), "test.taken", nil, nil) // refused, after the node has taken them
			}
			both := map[string]int{givenVisitor: theirs.pid, givenOwners: owners.pid}
			rows := func(ids ...string) { w.runs(rt.Peer, proto.StatusWorking, time.Now(), ids...) }
			ownersKeep := func(when string, p *testProc) {
				t.Helper()
				if as := w.calls(p, givenOwners); !all(as, givenOwners) {
					t.Errorf("%s: the owner's %s asked as %q", when, p.name, as)
				}
				w.checkLocal(p, false, when)
			}
			check := func(when string, told bool) {
				t.Helper()
				if as := w.calls(command, givenVisitor); !all(as, givenVisitor) {
					t.Errorf("%s: a command of the visitor's asked as %q", when, as)
				}
				want := map[bool]string{true: givenVisitor, false: "refused"}[told]
				if as := w.calls(command, "", givenOwners, piMadeUp); !all(as, want) {
					t.Errorf("%s: a command of the visitor's, naming others, asked as %q, want %q", when, as, want)
				}
				if got := w.lists(command, givenOwners); got != givenVisitor && got != "none" {
					t.Errorf("%s: a command of the visitor's was listed the tools of %q", when, got)
				}
				w.checkLocal(command, true, when)
				if told {
					ownersKeep(when, ownersCommand)
				}
				if as := w.calls(terminal, ""); !all(as, "") {
					t.Errorf("%s: the owner's terminal asked as %q", when, as)
				}
			}
			rows(givenOwners)
			workers(both)
			ownersKeep("with no visitor there", ownersCommand)

			asked, answer := make(chan map[string]any, 1), make(chan struct{})
			rt.onStart(func(p map[string]any) string {
				asked <- p
				<-answer
				return givenVisitor
			})
			done := make(chan error, 1)
			go func() {
				_, err := w.h.call("session.start", givenStart(w, runtime, givenVisitor))
				done <- err
			}()
			select {
			case p := <-asked:
				if p["session_id"] != givenVisitor {
					t.Errorf("asked for %v", p)
				}
			case err := <-done:
				t.Fatalf("not started: %v", err)
			}
			if st := string(w.h.state(givenVisitor)); !strings.Contains(st, `"visitor":true`) {
				t.Errorf("not kept as the visitor's when the runtime is asked: %s", st)
			}
			check("before the start is answered", true)
			rows(givenOwners) // a list from just before it
			check("before it is listed", true)
			close(answer)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			rows(givenOwners, givenVisitor)
			check("once it is listed", true)
			workers(map[string]int{givenOwners: owners.pid})
			check("once its runtime tells its process no more", true)

			w = watchTools(newVisitorNodeHarness(t, home, restarted(t, w.h)))
			check("after a restart, before the runtime is back", false)
			rt = w.givenRuntime(bridge, runtime)
			rows(givenOwners, givenVisitor)
			check("after a restart, before it tells the processes", false)
			workers(both)
			check("after a restart", true)

			w.runs(rt.Peer, proto.StatusOffline, time.Now(), givenOwners, givenVisitor)
			workers(map[string]int{givenOwners: owners.pid})
			check("once the session is closed", true)
			rows(givenOwners)
			check("once it is listed no more", true)
			later := bridge.child("owners-later-worker")
			rows(givenOwners, piOwners)
			workers(map[string]int{givenOwners: owners.pid, piOwners: later.pid})
			check("beside a session the owner started since", true)
			if as := w.calls(later.child("owners-later-command"), piOwners); !all(as, piOwners) {
				t.Errorf("a session the owner started since asked as %q", as)
			}
			theirs.kill()
			ownersKeep("once the visitor's process has ended", ownersCommand)
		})
	}
}

// A session the runtime answers under another id than the one it was given is stopped, and the start refused. One that was
// there before is left alone. A start is not sent when it would go to another runtime than the hub chose.
func TestAVisitorsStartAnsweredUnderAnotherIDIsStopped(t *testing.T) {
	if !slices.Contains(nodeproto.Announced, nodeproto.VisitorGivenID) {
		t.Error("the node does not say that it holds a runtime to the id given")
	}
	for _, runtime := range []string{"hermes", "kiro"} {
		t.Run(runtime, func(t *testing.T) {
			w, procs := watchTools(newVisitorNodeHarness(t, realHome(t), map[string]json.RawMessage{givenOwners: json.RawMessage(`{"launcher":"` + runtime + `"}`)})), newTestProcs(t)
			bridge := procs.start("bridge")
			rt := w.givenRuntime(bridge, runtime)
			w.runs(rt.Peer, proto.StatusIdle, time.Now(), givenOwners)
			starts := 0
			answers := func(id string) {
				rt.onStart(func(map[string]any) string { starts++; return id })
			}
			for _, id := range []string{piOther, givenOwners, ""} {
				answers(id)
				if raw, err := w.h.call("session.start", givenStart(w, runtime, givenVisitor)); err == nil {
					t.Errorf("answered as %q: %s", id, raw)
				}
				if st := string(w.h.state(givenOwners)); strings.Contains(st, `"visitor":true`) {
					t.Errorf("answered as %q: the owner's session is the visitor's: %s", id, st)
				}
			}
			if raw, err := w.h.call("sessions.list", map[string]any{}); err != nil || strings.Contains(string(raw), givenVisitor) {
				t.Errorf("a session that did not start is listed: %s %v", raw, err)
			}
			if got := rt.askedOf(piOther); !slices.Contains(got, "session.close") || !slices.Contains(got, "session.interrupt") {
				t.Errorf("the session it answered with was not stopped: %q", got)
			}
			if got := rt.askedOf(givenOwners); len(got) > 0 {
				t.Errorf("the owner's session was asked %q", got)
			}
			if st := string(w.h.state(piOther)); !strings.Contains(st, `"visitor":true`) {
				t.Errorf("the session it answered with is not the visitor's: %s", st)
			}
			before := starts
			answers(givenVisitor)
			for launcher, host := range map[string]string{runtime: "", "claude": "herdr", "claude-desktop": "", "codex-app": ""} {
				p := givenStart(w, "another", givenVisitor)
				p["launcher"], p["host"] = launcher, host
				if _, err := w.h.call("session.start", p); err == nil || starts != before {
					t.Errorf("a start for another runtime went on with %s: %v", launcher, err)
				}
			}
			if _, err := w.h.call("session.start", givenStart(w, runtime, givenVisitor)); err != nil {
				t.Errorf("a start under the id given: %v", err)
			}
			w.runs(rt.Peer, proto.StatusIdle, time.Now(), givenOwners, givenVisitor)
			theirs := bridge.child("visitors-worker")
			rt.tell(t, "runtime.session_pids", map[string]any{"pids": map[string]int{givenVisitor: theirs.pid}})
			inside := theirs.child("inside")
			command := inside.child("command")
			// What a runtime in it says of itself or of others changes nothing.
			in := w.givenRuntime(inside, "other")
			in.tell(t, "runtime.session_pids", map[string]any{"pids": map[string]int{givenOwners: command.pid, piOther: theirs.pid}})
			w.runs(in.Peer, proto.StatusIdle, time.Now(), piMadeUp)
			if as := w.calls(command, "", givenOwners, piOther, piMadeUp); !all(as, givenVisitor) {
				t.Errorf("a runtime inside the visitor's session made its command ask as %q", as)
			}
		})
	}
}

// A visitor's conversation on Kiro starts empty, under the id given, and is the visitor's before its first message.
func TestAVisitorsConversationOnKiro(t *testing.T) {
	const id = "kiro-01a20000-0000-7000-8000-0000000000a3"
	w, procs := watchTools(newVisitorNodeHarness(t, realHome(t), nil)), newTestProcs(t)
	rt := w.givenRuntime(procs.start("bridge"), "kiro")
	rt.onStart(func(p map[string]any) string {
		if p["session_id"] != id || p["prompt"] != nil || !strings.Contains(string(w.h.state(id)), `"visitor":true`) {
			t.Errorf("asked for %v, kept %s", p, w.h.state(id))
		}
		return id
	})
	raw, err := w.h.call("assistant.send", map[string]any{"launcher": "kiro", "visitor": true, "visitor_runtime": "kiro", "cwd": filepath.Join(w.h.dir, "assistant"),
		"new_session_id": id, "text": "How is the project?", "origin": "channel", "origin_known": true})
	if err != nil || !strings.Contains(string(raw), id) || !slices.Equal(rt.askedOf(id), []string{"session.send"}) {
		t.Fatalf("%s %v, asked %q", raw, err, rt.askedOf(id))
	}
	if st := string(w.h.state(id)); !strings.Contains(st, `"visitor":true`) || !strings.Contains(st, `"runtime_assistant":true`) {
		t.Errorf("kept as %s", st)
	}
	for _, p := range []map[string]any{
		{"launcher": "claude", "visitor_runtime": "kiro", "visitor": true}, {"launcher": "kiro", "visitor_runtime": "kiro"}, {"launcher": "kiro", "visitor": true},
	} {
		p["cwd"], p["new_session_id"], p["text"] = filepath.Join(w.h.dir, "assistant"), "kiro-01a20000-0000-7000-8000-0000000000a4", "hi"
		if raw, err := w.h.call("assistant.send", p); err == nil {
			t.Errorf("%v was answered %s", p, raw)
		}
	}
}

// Where nothing tells which process a session runs in, as on Windows or where the runtime's sessions run elsewhere, a
// visitor's start is refused with the reason, and the runtime is not asked.
func TestAVisitorsStartWhereItsProcessIsNotKnownSaysWhy(t *testing.T) {
	for _, runtime := range []string{"hermes", "kiro"} {
		w, procs := watchTools(newVisitorNodeHarness(t, realHome(t), nil)), newTestProcs(t)
		rt := w.givenRuntime(procs.start("bridge-"+runtime), runtime, "assistant", "remote_agent")
		rt.onStart(func(p map[string]any) string { t.Errorf("%s was asked for %v", runtime, p); return givenVisitor })
		starts := map[string]map[string]any{"session.start": givenStart(w, runtime, givenVisitor)}
		if runtime == "kiro" {
			starts["assistant.send"] = map[string]any{"launcher": "kiro", "visitor": true, "visitor_runtime": "kiro", "cwd": filepath.Join(w.h.dir, "assistant"),
				"new_session_id": "kiro-" + givenVisitor, "text": "How is the project?", "origin": "channel", "origin_known": true}
		}
		for method, p := range starts {
			_, err := w.h.call(method, p)
			if re := (*rpc.Error)(nil); !errors.As(err, &re) || re.Code != "visitor_system_unsupported" || re.Message == "" {
				t.Errorf("%s on %s: %v", method, runtime, err)
			}
		}
	}
}

// kill ends p.
func (p *testProc) kill() {
	p.procs.t.Helper()
	if proc, err := os.FindProcess(p.pid); err != nil || proc.Kill() != nil {
		p.procs.t.Fatalf("%s cannot be ended", p.name)
	}
	waitUntil(p.procs.t, p.name+" has ended", func() bool { return procinfo.StartMark(p.pid) == "" })
}
