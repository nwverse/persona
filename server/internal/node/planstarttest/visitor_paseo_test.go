//go:build !windows

package planstarttest_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func paseoStart(w *toolHub, launcher string) map[string]any {
	p := givenStart(w, "paseo", givenVisitor)
	p["launcher"], p["host"] = launcher, "paseo"
	return p
}

// A visitor's session in Paseo is theirs before Paseo is asked for it. Its commands ask as that session, or are refused,
// since Paseo does not say which process is whose. That holds while its daemon changes and after the node restarted. Where
// the daemon is not known, a start and a message are refused.
func TestAVisitorsSessionInPaseo(t *testing.T) {
	home := realHome(t)
	w, procs := watchTools(newVisitorNodeHarness(t, home, map[string]json.RawMessage{givenOwners: json.RawMessage(`{"launcher":"paseo"}`)})), newTestProcs(t)
	bridge, daemon, terminal := procs.start("bridge"), procs.start("daemon"), procs.start("terminal")
	command := daemon.child("visitors-agent").child("visitors-command")
	rt := w.givenRuntimeIn(bridge, "paseo", daemon.pid)
	rows := func(ids ...string) { w.runs(rt.Peer, proto.StatusWorking, time.Now(), ids...) }
	check := func(when string) {
		t.Helper()
		if as := w.calls(command, givenVisitor); !all(as, givenVisitor) {
			t.Errorf("%s: a command of the visitor's asked as %q", when, as)
		}
		if as := w.calls(command, "", givenOwners, piMadeUp); !all(as, "refused") {
			t.Errorf("%s: a command of the visitor's, naming others, asked as %q", when, as)
		}
		if got := w.lists(command, givenOwners); got != "none" {
			t.Errorf("%s: a command of the visitor's was listed the tools of %q", when, got)
		}
		w.checkLocal(command, true, when)
		if as := w.calls(terminal, ""); !all(as, "") {
			t.Errorf("%s: the owner's terminal asked as %q", when, as)
		}
	}
	rows(givenOwners)
	asked, answer, done := make(chan map[string]any, 1), make(chan struct{}), make(chan error, 1)
	rt.onStart(func(p map[string]any) string { asked <- p; <-answer; return givenVisitor })
	go func() { _, err := w.h.call("session.start", paseoStart(w, "paseo")); done <- err }()
	select {
	case p := <-asked:
		if p["session_id"] != givenVisitor || !strings.Contains(string(w.h.state(givenVisitor)), `"visitor":true`) {
			t.Errorf("asked for %v, kept %s", p, w.h.state(givenVisitor))
		}
	case err := <-done:
		t.Fatalf("not started: %v", err)
	}
	check("before the start is answered")
	rows(givenOwners)
	check("before it is listed")
	close(answer)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	rows(givenOwners, givenVisitor)
	check("once it is listed")
	w = watchTools(newVisitorNodeHarness(t, home, restarted(t, w.h)))
	check("after a restart, before the bridge is back")
	rt = w.givenRuntimeIn(bridge, "paseo", daemon.pid)
	check("after a restart, before the bridge says what it runs")
	rows(givenOwners, givenVisitor)
	check("after a restart")
	next := procs.start("next-daemon")
	rt.tell(t, "runtime.session_pids", map[string]any{"pids": map[string]int{"": next.pid}})
	command = next.child("next-command")
	rows(givenOwners, givenVisitor)
	check("once the daemon is another")

	rt.tell(t, "runtime.session_pids", map[string]any{"pids": map[string]int{}})
	rows(givenOwners, givenVisitor)
	send := func(id string) error {
		_, err := w.h.call("session.send", map[string]any{"session_id": id, "visitor": id == givenVisitor, "text": "more", "client_msg_id": id})
		return err
	}
	if err := send(givenVisitor); err == nil || !strings.Contains(err.Error(), "which session a command comes from") {
		t.Errorf("a message while the daemon is not known: %v", err)
	}
	if err := send(givenOwners); err != nil {
		t.Errorf("the owner's message: %v", err)
	}
	rt.onStart(func(map[string]any) string { t.Error("asked while the daemon is not known"); return piOther })
	p := paseoStart(w, "paseo")
	p["session_id"] = piOther
	if _, err := w.h.call("session.start", p); err == nil || !strings.Contains(err.Error(), "which session a command comes from") {
		t.Errorf("a start while the daemon is not known: %v", err)
	}
}

// What a runtime inside a visitor's session says of itself, Paseo's bridge among them, frees no command of that session.
func TestARuntimeInAVisitorsSessionIsNotBelievedAsPaseosBridge(t *testing.T) {
	w, procs := watchTools(newVisitorNodeHarness(t, realHome(t), nil)), newTestProcs(t)
	pi := procs.start("pi")
	rt, leave := w.piRuntime(pi, "pi-4242")
	w.startPiVisitor(procs.start("companion"))
	w.runs(rt, proto.StatusWorking, time.Now(), piVisitor)
	inside := pi.child("inside")
	command := inside.child("command")
	bridge := w.givenRuntimeIn(inside, "paseo", pi.pid)
	for _, ids := range [][]string{{piMadeUp}, {}} {
		w.runs(bridge.Peer, proto.StatusIdle, time.Now(), ids...)
		if as := w.calls(command, "", piOwners, piMadeUp); !all(as, piVisitor) {
			t.Errorf("its command asked as %q", as)
		}
	}
	leave()
	waitUntil(t, "Pi's connection is gone", func() bool {
		raw, _ := w.h.call("sessions.list", map[string]any{})
		return !strings.Contains(string(raw), `"status":"working"`)
	})
	if as := w.calls(command, "", piOwners, piMadeUp); !all(as, piVisitor) {
		t.Errorf("once Pi is not connected, its command asked as %q", as)
	}
}

// While Paseo has a visitor's session open, nothing tells which of its Agents asks, so the owner's are refused there, and
// told why and what to do. That ends by itself: once the session is closed, once Paseo lists it no more without a word, once
// Paseo has started again, and once Paseo and its bridge are gone, also when the node started again meanwhile.
func TestTheOwnersAgentsInPaseoComeBackOnceNoVisitorIsThere(t *testing.T) {
	home := realHome(t)
	w, procs := watchTools(newVisitorNodeHarness(t, home, map[string]json.RawMessage{givenOwners: json.RawMessage(`{"launcher":"paseo"}`)})), newTestProcs(t)
	bridge, daemon, elsewhere := procs.start("bridge"), procs.start("daemon"), procs.start("elsewhere")
	owners := daemon.child("owners-agent").child("owners-command")
	rt := w.givenRuntimeIn(bridge, "paseo", daemon.pid)
	ask := func(p *testProc, kind string) string {
		line, _ := json.Marshal(map[string]any{"kind": kind, "name": "example_tool", "args": map[string]any{}, "session_id": givenOwners})
		return w.ask(p, string(line))
	}
	check := func(when string, open bool) {
		t.Helper()
		as := w.calls(owners, givenOwners)
		if !all(as, map[bool]string{true: "refused", false: givenOwners}[open]) {
			t.Errorf("%s: the owner's Agent asked as %q", when, as)
		}
		for _, kind := range []string{"mcp.tools", "mcp.call", "cli.call"} {
			answer := ask(owners, kind)
			if saysAVisitorIsOpen(answer, "Paseo") != open || open && !strings.Contains(answer, `"error"`) && !strings.Contains(answer, `"is_error":true`) {
				t.Errorf("%s: %s was answered %s", when, kind, answer)
			}
		}
		for _, line := range localRequests(t) {
			if answer := w.ask(owners, line); saysAVisitorIsOpen(answer, "Paseo") != open {
				t.Errorf("%s: %s was answered %s", when, line, answer)
			}
		}
		if as := w.calls(elsewhere, givenOwners); !all(as, givenOwners) {
			t.Errorf("%s: outside Paseo the owner asked as %q", when, as)
		}
	}
	child := "" // of the Agent the visitor's one started
	lists := func(visitors string) {
		t.Helper()
		rows := []any{map[string]any{"session_id": givenOwners, "cwd": w.h.cwd, "status": proto.StatusWorking, "updated_at": time.Now()}}
		if visitors != "" {
			rows = append(rows, map[string]any{"session_id": givenVisitor, "cwd": w.h.cwd, "status": visitors, "updated_at": time.Now()})
		}
		if child != "" {
			rows = append(rows, map[string]any{"session_id": piOther, "parent_session_id": givenVisitor, "cwd": w.h.cwd, "status": child, "updated_at": time.Now()})
		}
		rt.tell(t, "runtime.sessions", map[string]any{"sessions": rows})
		_ = rt.Call(t.Context(), "test.taken", nil, nil) // refused, after the node has taken the list
	}
	rt.onStart(func(map[string]any) string { return givenVisitor })
	lists("")
	check("with no visitor", false)
	if _, err := w.h.call("session.start", paseoStart(w, "paseo")); err != nil {
		t.Fatal(err)
	}
	lists(proto.StatusWorking)
	check("while the visitor's session works", true)
	lists(proto.StatusIdle)
	check("while it is open", true)
	lists(proto.StatusOffline)
	check("once it is closed", false)
	lists(proto.StatusWorking)
	check("once it is opened again", true)
	lists("")
	check("once Paseo lists it no more", false)
	lists(proto.StatusWorking)
	check("once it is there again", true)
	child = proto.StatusWorking
	lists(proto.StatusWorking)
	lists("")
	check("while an Agent it started goes on", true)
	child = proto.StatusOffline
	lists("")
	check("once that one is closed too", false)
	lists(proto.StatusWorking)
	child = ""

	w = watchTools(newVisitorNodeHarness(t, home, restarted(t, w.h)))
	check("after the node started again, before the bridge is back", true)
	rt = w.givenRuntimeIn(bridge, "paseo", daemon.pid)
	lists("")
	check("once the bridge is back without it", false)
	lists(proto.StatusWorking)
	check("before Paseo starts again", true)

	next := procs.start("next-daemon")
	owners = next.child("owners-next-agent").child("owners-next-command")
	rt.tell(t, "runtime.session_pids", map[string]any{"pids": map[string]int{"": next.pid}})
	lists(proto.StatusOffline)
	check("once Paseo has started again, with the visitor's session closed", false)
	lists(proto.StatusWorking)
	check("once it is opened there", true)
	rt.leave()
	next.kill()
	last := procs.start("last-daemon")
	owners = last.child("owners-last-agent").child("owners-last-command")
	waitUntil(t, "Paseo has ended", func() bool { return all(w.calls(owners, givenOwners), givenOwners) })
	check("once Paseo has ended, and its bridge with it", false)
}
