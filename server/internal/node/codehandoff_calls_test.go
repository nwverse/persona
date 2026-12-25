//go:build !node_shard || node_codex

package node

import (
	"bufio"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/workspace/codehandoff"
	"github.com/nwverse/persona/server/internal/proto"
	wire "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// lentNode is a node with an open copy and the record of one session in it; end is when the handoff ends.
func lentNode(t *testing.T, session string, end time.Time) (n *Node, tree string) {
	t.Helper()
	n, _ = runtimeNode(t)
	return n, lend(t, n, session, end)
}

func lend(t *testing.T, n *Node, session string, end time.Time) (tree string) {
	t.Helper()
	const id = "ho_0123456789abcdef01234567"
	tree = filepath.Join(n.dir, codehandoff.DirName, "work", id, "tree")
	records := filepath.Join(n.dir, codehandoff.DirName, "records")
	raw, err := json.Marshal(map[string]any{"side": "work", "phase": wire.CodeHandoffActive, "tree": "tree", "sessions": []string{session},
		"grant": wire.CodeHandoffGrant{ID: id, TodoID: "todo_1", SourceID: "a", TargetID: "b", Access: wire.CodeHandoffEdit, ExpiresAt: end, MaxBytes: 1 << 20}})
	if err := errors.Join(err, os.MkdirAll(tree, 0o700), os.MkdirAll(records, 0o700), os.WriteFile(filepath.Join(records, "work-"+id+".json"), raw, 0o600)); err != nil {
		t.Fatal(err)
	}
	return tree
}

func refusedWith(err error) string {
	var e *rpc.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

func TestAnExpiredCopyTakesNoSessionCall(t *testing.T) {
	n, tree := lentNode(t, "s1", time.Now().Add(-time.Second))
	n.agents["s1"] = host.Agent{PaneID: "w1:p1", Cwd: tree}
	params := json.RawMessage(`{"session_id":"s1","text":"go on","id":"card"}`)
	for _, m := range []string{"codex.answer", "codex.owner_answer", "session.queue.send_now", "session.queue.edit", "session.rewind", "session.send",
		"session.keys", "session.modes", "session.rename", "session.switch", "session.codex.takeover.commit", "session.claude.takeover.commit", "start.continue"} {
		if _, err := n.handleMethod(t.Context(), m, params); refusedWith(err) != wire.CodeHandoffExpired {
			t.Errorf("%s got %v", m, err)
		}
	}
	// What was let through before and waited, and what is not a call.
	if err := n.sendLocked(t.Context(), "s1", "go on", nil, sendOpts{}); refusedWith(err) != wire.CodeHandoffExpired {
		t.Errorf("a message that waited got %v", err)
	}
	if n.answerReaches(proto.Interaction{SessionID: "s1"}) || n.answerReaches(proto.Interaction{Cwd: tree}) {
		t.Error("a late answer to a card goes in")
	}
	if !n.answerReaches(proto.Interaction{SessionID: "s2", Cwd: n.home}) {
		t.Error("an answer to a session elsewhere is dropped")
	}
}

// The owner's yes to a card that was open when the copy closed allows nothing.
func TestALateYesAllowsNothing(t *testing.T) {
	for name, end := range map[string]time.Duration{"open": time.Hour, "expired": -time.Second} {
		n, hub := runtimeNode(t)
		tree, yes := lend(t, n, "s1", time.Now().Add(end)), true
		hub.mu.Lock()
		hub.resolve = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: &yes} }
		hub.mu.Unlock()
		now := time.Now()
		res, ok, err := n.ask(t.Context(), proto.Interaction{ID: "ix_1", SessionID: "s1", Cwd: tree, Kind: proto.IxPermission, ToolName: "Bash", CreatedAt: now, ExpiresAt: now.Add(time.Minute)})
		if open := name == "open"; err != nil || ok != open || (res.Allow != nil) != open {
			t.Errorf("%s: %+v, %v, %v", name, res, ok, err)
		}
	}
}

type typedControl struct {
	fakeTermControl
	got string
}

func (c *typedControl) Input(text string) error { c.got += text; return nil }

func TestKeysTypedInAWatchedTerminalStopAtTheEnd(t *testing.T) {
	for name, end := range map[string]time.Duration{"open": time.Hour, "expired": -time.Second} {
		n, tree := lentNode(t, "s1", time.Now().Add(end))
		n.agents["s1"] = host.Agent{PaneID: "w1:p1", Cwd: tree}
		c := &typedControl{fakeTermControl: fakeTermControl{done: make(chan struct{})}}
		s := newTestStream(func() {}, nil)
		s.SetControl(c)
		n.setTermStream("s1", s)
		n.onTerminalEvent("terminal.input", json.RawMessage(`{"session_id":"s1","text":"ls"}`))
		if got := c.got; (got == "ls") != (name == "open") {
			t.Errorf("%s: the terminal got %q", name, got)
		}
	}
}

// A Codex that waited for its first message is written to under the id it had, while its handoff lasts and no longer;
// the earlier id of another Codex opens nothing.
func TestAWaitingCodexKeepsItsEarlierID(t *testing.T) {
	wait, other := codexWaitID(), codexWaitID()
	for name, end := range map[string]time.Duration{"open": time.Hour, "expired": -time.Second} {
		n, tree := lentNode(t, wait, time.Now().Add(end))
		n.agents["thread"], n.agents["outside"] = host.Agent{PaneID: "w1:p1", Cwd: tree}, host.Agent{PaneID: "w1:p2", Cwd: n.home}
		n.codexAttached = map[string]codexAttach{wait: {thread: "thread", at: time.Now()}, other: {thread: "outside", at: time.Now()}}
		send := func(id string) string {
			_, _, _, err := n.codeHandoffs().Admit(t.Context(), "session.send", json.RawMessage(`{"session_id":"`+id+`"}`))
			return refusedWith(err)
		}
		want := map[string]string{"open": "", "expired": wire.CodeHandoffExpired}[name]
		if got := send(wait); got != want {
			t.Errorf("%s: under the earlier id %q, want %q", name, got, want)
		}
		if got := send(other); got != "" {
			t.Errorf("%s: a Codex outside is held: %q", name, got)
		}
		if name == "open" { // the earlier id now leads out of the copy: it must not count as the one session that runs
			n.codexAttached[wait] = codexAttach{thread: "outside", at: time.Now()}
			delete(n.agents, "outside")
			if got := send(wait); got != wire.CodeHandoffDenied {
				t.Errorf("an id that leads to another session got %q", got)
			}
		}
	}
}

// Everything typed into a pane goes through three functions, whatever timer, queue or repeat asked for it.
func TestNothingIsTypedIntoAClosedCopy(t *testing.T) {
	for name, end := range map[string]time.Duration{"open": time.Hour, "expired": -time.Second} {
		n, tree := lentNode(t, "s1", time.Now().Add(end))
		n.agents["s1"] = host.Agent{PaneID: "w1:p1", Cwd: tree}
		n.layouts = map[string]layout{host.Herdr: {panes: []host.Agent{{PaneID: "w1:p2", Cwd: tree}, {PaneID: "w1:p3", Cwd: n.home}}}}
		want := map[string]string{"open": "", "expired": wire.CodeHandoffExpired}[name]
		for _, pane := range []string{"w1:p1", "w1:p2", "w1:p3"} { // the Agent's, a shell left in the copy, one elsewhere
			want := map[bool]string{true: "", false: want}[pane == "w1:p3"]
			for what, err := range map[string]error{
				"prompt": n.hostPrompt(t.Context(), pane, "go on"), "text": n.sendText(t.Context(), pane, "go on"),
				"enter": n.sendKeys(t.Context(), pane, "enter"), "a choice": n.sendKeys(t.Context(), pane, "esc", "2"),
			} {
				if got := refusedWith(err); got != want {
					t.Errorf("%s: %s into %s got %v, want %q", name, what, pane, err, want)
				}
			}
			if err := deliveryRefusal(n.hostPrompt(t.Context(), pane, "go on")); want != "" && refusedWith(err) != want {
				t.Errorf("%s: the sender is told %v, as if it might have gone in", name, err)
			}
			if err := n.sendKeys(t.Context(), pane, "ctrl+c"); refusedWith(err) != "" {
				t.Errorf("%s: the Agent in %s cannot be ended: %v", name, pane, err)
			}
		}
	}
}

func TestACodexInAClosedCopyGetsNoTurn(t *testing.T) {
	for name, end := range map[string]time.Duration{"open": time.Hour, "expired": -time.Second} {
		n, hub, f, c, id := codexRemoteAskFixture(t)
		lend(t, n, id, time.Now().Add(end))
		open, yes, now := name == "open", true, time.Now()
		if err := n.sendCodex(t.Context(), id, "go on", nil); (err == nil) != open || (f.count("turn/start") == 1) != open {
			t.Errorf("%s: %v, %d turns", name, err, f.count("turn/start"))
		}
		hub.mu.Lock()
		hub.answer = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: &yes} }
		hub.mu.Unlock()
		if _, ok := c.askRemote(t.Context(), proto.Interaction{ID: "ix_1", SessionID: id, Kind: proto.IxPermission, CreatedAt: now, ExpiresAt: now.Add(time.Minute)}, ""); ok != open {
			t.Errorf("%s: the owner's yes counted: %v", name, ok)
		}
	}
}

func TestAnApprovedPlanStaysWithinTheGrant(t *testing.T) {
	n, tree := lentNode(t, "s1", time.Now().Add(time.Hour))
	for mode, want := range map[string]string{"bypassPermissions": "default", "auto": "default", "dontAsk": "default", "": "default", "acceptEdits": "acceptEdits"} {
		for _, ix := range []proto.Interaction{{SessionID: "s1"}, {SessionID: "unknown", Cwd: tree}} {
			if got := n.planAfter(ix, proto.Resolution{Mode: mode}, ix.SessionID); got != want {
				t.Errorf("a plan approved with %q goes on in %q, want %q", mode, got, want)
			}
		}
		n.state.put("reader", sessionState{DispatchReadonly: true})
		if got := n.planAfter(proto.Interaction{Cwd: tree}, proto.Resolution{Mode: mode}, "reader"); got != "default" {
			t.Errorf("a session the hooks hold read-only goes on in %q", got)
		}
		if got := n.planAfter(proto.Interaction{}, proto.Resolution{Mode: "auto"}, "s2"); got != "auto" {
			t.Errorf("a plan elsewhere goes on in %q", got)
		}
	}
}

func TestALookAskedForDuringAnotherIsNotLost(t *testing.T) {
	n, _ := lentNode(t, "s1", time.Now().Add(-time.Second))
	for range 3 {
		n.sweepCodeHandoffs(t.Context())
	}
	waitFor(t, "the looks to end", func() bool { return n.handoffSweeps.Load() == 0 })
}

func TestNoPreviewServerInACopy(t *testing.T) {
	n, tree := lentNode(t, "s1", time.Now().Add(time.Hour))
	if _, _, err := n.previewTerminal(t.Context(), "", "w1", tree, "web"); refusedWith(err) != wire.CodeHandoffDenied {
		t.Errorf("a preview server in a copy got %v", err)
	}
	if _, _, err := n.previewTerminal(t.Context(), "", "w1", n.home, "web"); refusedWith(err) == wire.CodeHandoffDenied {
		t.Error("a preview server elsewhere is refused")
	}
}

// A tool's answer that comes after the handoff ended is not handed to its Agent; one that took its work back gets it.
func TestALateToolAnswerIsKept(t *testing.T) {
	for name, tc := range map[string]struct {
		end         time.Duration
		phase, tool string
		given       bool
	}{
		"open": {time.Hour, string(wire.CodeHandoffActive), "kb_search", true}, "expired": {-time.Second, string(wire.CodeHandoffActive), "kb_search", false},
		"returned": {time.Hour, string(wire.CodeHandoffFrozen), "kb_search", true}, "deleted": {-time.Second, string(wire.CodeHandoffPurgedNow), "kb_search", true},
		"its own": {-time.Second, string(wire.CodeHandoffActive), "code_handoff", true},
	} {
		n, hub := runtimeNode(t)
		lend(t, n, "s1", time.Now().Add(tc.end))
		records := filepath.Join(n.dir, codehandoff.DirName, "records", "work-ho_0123456789abcdef01234567.json")
		raw, err := os.ReadFile(records)
		raw = []byte(strings.Replace(string(raw), `"phase":"`+string(wire.CodeHandoffActive)+`"`, `"phase":"`+tc.phase+`"`, 1))
		if err := errors.Join(err, os.WriteFile(records, raw, 0o600)); err != nil {
			t.Fatal(err)
		}
		hub.mu.Lock()
		hub.answer = func(method string, _ json.RawMessage) (any, error, bool) {
			return proto.TextResult("the answer", false), nil, method == "mcp.call"
		}
		hub.mu.Unlock()
		dir, err := os.MkdirTemp("/tmp", "ch")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(dir)
		ln, err := net.Listen("unix", filepath.Join(dir, "s"))
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		go func() {
			if conn, err := ln.Accept(); err == nil {
				n.serveSock(t.Context(), conn)
			}
		}()
		conn, err := net.Dial("unix", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if _, err := conn.Write([]byte(`{"kind":"mcp.call","session_id":"s1","name":"` + tc.tool + `","args":{}}` + "\n")); err != nil {
			t.Fatal(err)
		}
		reply, err := bufio.NewReader(conn).ReadString('\n')
		if err != nil || strings.Contains(reply, "the answer\"") != tc.given {
			t.Errorf("%s: %q, %v", name, reply, err)
		}
	}
}
