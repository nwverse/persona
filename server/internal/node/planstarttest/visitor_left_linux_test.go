package planstarttest_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// startBehind starts process name behind what goes before it.
func (p *testProcs) startBehind(name string, before []string) *testProc {
	p.t.Helper()
	args := append(before, os.Args[0])
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Env = append(os.Environ(), p.env(name)...)
	if err := cmd.Start(); err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return p.wait(name)
}

// visitorRun is what the node tells runtime rt to put before the program of session.
func visitorRun(t *testing.T, rt *rpc.Peer, session string) []string {
	t.Helper()
	var res struct {
		Command []string `json:"command"`
	}
	if err := rt.Call(t.Context(), "runtime.visitor_run", map[string]string{"session_id": session}, &res); err != nil {
		t.Fatal(err)
	}
	return res.Command
}

func (p *testProc) end() {
	p.procs.t.Helper()
	p.ended = true
	mark := procinfo.StartMark(p.pid)
	proc, _ := os.FindProcess(p.pid)
	_ = proc.Kill()
	waitUntil(p.procs.t, p.name+" has ended", func() bool { return procinfo.StartMark(p.pid) != mark })
}

func parentOf(pid int) int { parent, _ := procinfo.Parent(pid); return parent }

// A command that has left the program of a visitor's session is still that session's: while the session is open, once it
// has ended, and after the node started again. The owner's own programs keep their tools all the while.
func TestACommandThatLeftAVisitorsSessionIsItsOwn(t *testing.T) {
	home := realHome(t)
	states := map[string]json.RawMessage{piOwners: json.RawMessage(`{"launcher":"pi-web"}`), piOther: json.RawMessage(`{"visitor":true,"launcher":"claude","stop_cause":"exit"}`)}
	w, procs := watchTools(newVisitorNodeHarness(t, home, states)), newTestProcs(t)
	owners := procs.start("owners") // started before the visitor's, as a server of the owner's terminals is
	timer := owners.orphan("timer")
	rt, _ := w.runtimeOf(procs.start("runtime"), "kiro", "kiro")
	for _, session := range []string{piOwners, piMadeUp, ""} {
		if got := visitorRun(t, rt, session); len(got) > 0 {
			t.Errorf("the program of %q is to run behind %q", session, got)
		}
	}
	program := procs.startBehind("program", visitorRun(t, rt, piOther))
	left := program.detached("left")
	below := left.child("its-child")
	beside := program.child("beside")                                                        // it has not left the program, and nothing lists the session
	another := procs.startBehind("another", nodekit.VisitorRunPrefix(os.Args[0], piVisitor)) // of a session there is no record of
	unknown := another.detached("unknown")
	named := []string{"", piOwners, piMadeUp, piOther}
	check := func(when string) {
		t.Helper()
		for _, p := range []*testProc{program, beside, left, below} {
			if p.ended {
				continue
			}
			w.checkLocal(p, true, when)
			if as := w.calls(p, named...); !all(as, piOther) {
				t.Errorf("%s: %s asked as %q", when, p.name, as)
			}
		}
		if got := w.lists(left, piOwners); got != piOther {
			t.Errorf("%s: a command that left was listed the tools of %q", when, got)
		}
		if as := w.calls(unknown, append(named, piVisitor)...); !all(as, "refused") {
			t.Errorf("%s: a command that left a session there is no record of asked as %q", when, as)
		}
		w.checkLocal(unknown, true, when)
		for _, p := range []*testProc{owners, timer, owners.child("owners-" + strings.ReplaceAll(when, " ", "-"))} {
			if as := w.calls(p, piOwners); !all(as, piOwners) {
				t.Errorf("%s: the owner's %s asked as %q", when, p.name, as)
			}
			w.checkLocal(p, false, when)
		}
	}
	check("while the program runs")
	w = watchTools(newVisitorNodeHarness(t, home, restarted(t, w.h)))
	check("after the node started again beside the program")
	keeper := parentOf(left.pid)
	program.end()
	beside.ended = true // with the program, whose group it is in
	another.end()
	check("after the program ended")
	w = watchTools(newVisitorNodeHarness(t, home, restarted(t, w.h)))
	check("after the node started again")
	below.end()
	left.end()
	waitUntil(t, "nothing of the visitor's is left", func() bool { return procinfo.StartMark(keeper) == "" })
}

// A Pi that Persona starts in a terminal for a visitor: what leaves it is a visitor's, and can name no session. Once Pi
// runs a session of the owner's, its commands are the owner's again, and those that left before are not.
func TestACommandThatLeftAVisitorsTerminalPiIsAVisitors(t *testing.T) {
	home := realHome(t)
	h := newVisitorNodeHarness(t, home, map[string]json.RawMessage{piOwners: json.RawMessage(`{"launcher":"pi"}`)})
	w, procs := watchTools(h), newTestProcs(t)
	script := "#!/bin/sh\n" + strings.Join(procs.env("pi"), " ") + ` exec "` + os.Args[0] + "\"\n"
	if err := os.WriteFile(filepath.Join(home, ".local", "bin", "pi"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	typed := make(chan string, 4)
	h.herdr.mu.Lock()
	h.herdr.agentType, h.herdr.onTyped = "pi", func(cmd string) { typed <- cmd }
	h.herdr.mu.Unlock()
	started := make(chan error, 1)
	go func() {
		_, err := h.call("session.start", map[string]any{"launcher": "pi", "agent_type": "pi", "visitor": true, "cwd": h.cwd})
		started <- err
	}()
	var line string
	select {
	case line = <-typed:
	case err := <-started:
		t.Fatalf("it started without a terminal: %v", err)
	case <-time.After(20 * time.Second):
		t.Fatal("nothing was typed")
	}
	shell := exec.Command("/bin/bash", "-c", line+"\nexit $?")
	if err := shell.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = shell.Process.Kill(); _ = shell.Wait() })
	pi := procs.wait("pi")
	command := pi.child("command")
	if as := w.calls(command, "", piOwners); !all(as, "refused") {
		t.Errorf("before Pi has told its session, a command of its asked as %q", as)
	}
	w.checkLocal(command, true, "before Pi has told its session")
	rt, _ := w.piRuntime(pi, "pi-4242")
	if err := rt.Notify("runtime.sessions", map[string]any{"sessions": []any{map[string]any{"session_id": piVisitor, "cwd": h.cwd, "agent": "pi", "status": proto.StatusIdle, "pane_id": "w1:p1"}}}); err != nil {
		t.Fatal(err)
	}
	if err := <-started; err != nil {
		t.Fatal(err)
	}
	left := pi.detached("left")
	named := []string{"", piOwners, piVisitor}
	if as := w.calls(command, named...); !all(as, piVisitor) {
		t.Errorf("a command of Pi's asked as %q", as)
	}
	if as := w.calls(left, named...); !all(as, "refused") && !all(as, piVisitor) {
		t.Errorf("a command that left asked as %q", as)
	}
	w.runs(rt, proto.StatusIdle, time.Now(), piOwners)
	if as := w.calls(command, piOwners); !all(as, piOwners) {
		t.Errorf("a command of Pi's, once it runs a session of the owner's, asked as %q", as)
	}
	w.checkLocal(command, false, "once Pi runs a session of the owner's")
	if res := callFrom(t, rt, piOwners); res.IsError {
		t.Errorf("Pi asking for the owner's session was answered %+v", res)
	}
	if as := w.calls(left, "", piOwners); !all(as, "refused") {
		t.Errorf("once Pi runs a session of the owner's, a command that left asked as %q", as)
	}
	pi.end()
	if err := shell.Wait(); err == nil || shell.ProcessState.ExitCode() != 137 {
		t.Errorf("the terminal saw Pi end as %v", err)
	}
	if as := w.calls(left, named...); !all(as, "refused") {
		t.Errorf("after Pi ended a command that left asked as %q", as)
	}
	w.checkLocal(left, true, "after Pi ended")
}

// Only the parent of a visitor's program is taken for one: a program of the owner's that is called with much the same words
// keeps its tools, and so does what it starts.
func TestAnOwnersProgramIsNoVisitorsParent(t *testing.T) {
	w, procs := watchTools(newVisitorNodeHarness(t, realHome(t), map[string]json.RawMessage{piOwners: json.RawMessage(`{"launcher":"pi-web"}`)})), newTestProcs(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, nodekit.VisitorRunCommand), []byte("\""+os.Args[0]+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", nodekit.VisitorRunCommand, "--keep", "mine", "all", "of", "it")
	cmd.Dir, cmd.Env = dir, append(os.Environ(), procs.env("owners")...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	owners := procs.wait("owners")
	for _, p := range []*testProc{owners, owners.child("owners-command")} {
		if as := w.calls(p, piOwners); !all(as, piOwners) {
			t.Errorf("the owner's %s asked as %q", p.name, as)
		}
		w.checkLocal(p, false, "below a program with much the same words")
	}
}
