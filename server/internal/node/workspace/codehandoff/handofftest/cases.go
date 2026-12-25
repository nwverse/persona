// Package handofftest holds what a node must do about a lent copy's sessions (docs/server/code-handoff.md), told in terms
// of the few functions it gives here, so that its root package only ties them together.
//
//persona:layer testkit
package handofftest

import (
	"bufio"
	"context"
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
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	wire "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/rpc"
)

const id = "ho_0123456789abcdef01234567"

// Lend makes an open copy in a node's data folder, with the record of one session in it, and answers the copy's folder.
func Lend(t *testing.T, dir, session string, end time.Time) (tree string) {
	t.Helper()
	tree = filepath.Join(dir, codehandoff.DirName, "work", id, "tree")
	raw, err := json.Marshal(map[string]any{"side": "work", "phase": wire.CodeHandoffActive, "tree": "tree", "sessions": []string{session},
		"grant": wire.CodeHandoffGrant{ID: id, TodoID: "todo_1", SourceID: "a", TargetID: "b", Access: wire.CodeHandoffEdit, ExpiresAt: end, MaxBytes: 1 << 20}})
	if err := errors.Join(err, os.MkdirAll(tree, 0o700), os.MkdirAll(filepath.Dir(record(dir)), 0o700), os.WriteFile(record(dir), raw, 0o600)); err != nil {
		t.Fatal(err)
	}
	return tree
}

func record(dir string) string {
	return filepath.Join(dir, codehandoff.DirName, "records", "work-"+id+".json")
}

// OpenAndExpired runs do for a handoff that lasts and for one that is over.
func OpenAndExpired(t *testing.T, do func(t *testing.T, end time.Time, open bool)) {
	t.Run("open", func(t *testing.T) { do(t, time.Now().Add(time.Hour), true) })
	t.Run("expired", func(t *testing.T) { do(t, time.Now().Add(-time.Second), false) })
}

// Code is the code of a refusal, "" for anything else.
func Code(err error) string {
	var e *rpc.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// NoCall checks an expired copy: call is a call to the node, waited a message let through before that now goes in, and
// reaches whether an answer to a card still goes to its session.
func NoCall(t *testing.T, tree, home string, call func(ctx context.Context, method string, params json.RawMessage) (any, error), waited error, reaches func(proto.Interaction) bool) {
	params := json.RawMessage(`{"session_id":"s1","text":"go on","id":"card"}`)
	for _, m := range []string{"codex.answer", "codex.owner_answer", "session.queue.send_now", "session.queue.edit", "session.rewind", "session.send",
		"session.keys", "session.modes", "session.rename", "session.switch", "session.codex.takeover.commit", "session.claude.takeover.commit", "start.continue"} {
		if _, err := call(t.Context(), m, params); Code(err) != wire.CodeHandoffExpired {
			t.Errorf("%s got %v", m, err)
		}
	}
	if Code(waited) != wire.CodeHandoffExpired {
		t.Errorf("a message that waited got %v", waited)
	}
	if reaches(proto.Interaction{SessionID: "s1"}) || reaches(proto.Interaction{Cwd: tree}) {
		t.Error("a late answer to a card goes in")
	}
	if !reaches(proto.Interaction{SessionID: "s2", Cwd: home}) {
		t.Error("an answer to a session elsewhere is dropped")
	}
}

// Card is a permission card of session.
func Card(session, tree string) proto.Interaction {
	now := time.Now()
	return proto.Interaction{ID: "ix_1", SessionID: session, Cwd: tree, Kind: proto.IxPermission, ToolName: "Bash", CreatedAt: now, ExpiresAt: now.Add(time.Minute)}
}

// Yes is the owner's yes to a card.
func Yes(proto.Interaction) proto.Resolution { yes := true; return proto.Resolution{Allow: &yes} }

// Terminal is a driven terminal that keeps what is typed into it.
type Terminal struct {
	host.Control
	Got string
}

func (c *Terminal) Input(text string) error { c.Got += text; return nil }

// EarlierID checks a Codex that waited for its first message: it is written to under the id it had while its handoff
// lasts and no longer, and the earlier id of another Codex opens nothing. lead makes the id lead out of the copy.
func EarlierID(t *testing.T, open bool, admit func(id string) error, wait, other string, lead func()) {
	want := map[bool]string{false: wire.CodeHandoffExpired}[open]
	if got := Code(admit(wait)); got != want {
		t.Errorf("under the earlier id %q, want %q", got, want)
	}
	if got := Code(admit(other)); got != "" {
		t.Errorf("a Codex outside is held: %q", got)
	}
	if open {
		lead() // it must not count as the one session that runs
		if got := Code(admit(wait)); got != wire.CodeHandoffDenied {
			t.Errorf("an id that leads to another session got %q", got)
		}
	}
}

// Typing is every way a node types into a pane, whatever timer, queue or repeat asked for it.
type Typing struct {
	Prompt, Text func(ctx context.Context, pane, text string) error
	Keys         func(ctx context.Context, pane string, keys ...string) error
	Told         func(error) error // what a sender is told of a prompt that failed
}

// Check looks at panes in the copy (the Agent's, a shell it left) and at one elsewhere.
func (n Typing) Check(t *testing.T, open bool, inCopy []string, elsewhere string) {
	for _, pane := range append(inCopy, elsewhere) {
		want := map[bool]string{false: wire.CodeHandoffExpired}[open || pane == elsewhere]
		for what, err := range map[string]error{"prompt": n.Prompt(t.Context(), pane, "go on"), "text": n.Text(t.Context(), pane, "go on"),
			"enter": n.Keys(t.Context(), pane, "enter"), "a choice": n.Keys(t.Context(), pane, "esc", "2")} {
			if got := Code(err); got != want {
				t.Errorf("%s into %s got %v, want %q", what, pane, err, want)
			}
		}
		if err := n.Told(n.Prompt(t.Context(), pane, "go on")); want != "" && Code(err) != want {
			t.Errorf("the sender is told %v, as if it might have gone in", err)
		}
		if err := n.Keys(t.Context(), pane, "ctrl+c"); Code(err) != "" {
			t.Errorf("the Agent in %s cannot be ended: %v", pane, err)
		}
	}
}

// Plans checks the mode after an approved plan. reader is a session the hooks hold read-only.
func Plans(t *testing.T, tree, reader string, after func(proto.Interaction, proto.Resolution, string) string) {
	for mode, want := range map[string]string{"bypassPermissions": "default", "auto": "default", "dontAsk": "default", "": "default", "acceptEdits": "acceptEdits"} {
		for _, ix := range []proto.Interaction{{SessionID: "s1"}, {SessionID: "unknown", Cwd: tree}} {
			if got := after(ix, proto.Resolution{Mode: mode}, ix.SessionID); got != want {
				t.Errorf("a plan approved with %q goes on in %q, want %q", mode, got, want)
			}
		}
		if got := after(proto.Interaction{Cwd: tree}, proto.Resolution{Mode: mode}, reader); got != "default" {
			t.Errorf("a session the hooks hold read-only goes on in %q", got)
		}
		if got := after(proto.Interaction{}, proto.Resolution{Mode: "auto"}, "s2"); got != "auto" {
			t.Errorf("a plan elsewhere goes on in %q", got)
		}
	}
}

// LateTool checks that a tool's answer that comes after the handoff ended is not handed to its Agent, and that one that
// took its work back gets it. node answers a new node's data folder and its local socket's server; its hub answers
// mcp.call with Answer.
func LateTool(t *testing.T, node func(t *testing.T) (dir string, serve func(net.Conn))) {
	for name, tc := range map[string]struct {
		end   time.Duration
		phase wire.CodeHandoffPhase
		tool  string
		given bool
	}{
		"open": {time.Hour, wire.CodeHandoffActive, "kb_search", true}, "expired": {-time.Second, wire.CodeHandoffActive, "kb_search", false},
		"returned": {time.Hour, wire.CodeHandoffFrozen, "kb_search", true}, "deleted": {-time.Second, wire.CodeHandoffPurgedNow, "kb_search", true},
		"its own": {-time.Second, wire.CodeHandoffActive, "code_handoff", true},
	} {
		t.Run(name, func(t *testing.T) {
			data, serve := node(t)
			Lend(t, data, "s1", time.Now().Add(tc.end))
			raw, err := os.ReadFile(record(data))
			raw = []byte(strings.Replace(string(raw), `"phase":"`+string(wire.CodeHandoffActive)+`"`, `"phase":"`+string(tc.phase)+`"`, 1))
			dir, err2 := os.MkdirTemp("/tmp", "ch")
			if err := errors.Join(err, err2, os.WriteFile(record(data), raw, 0o600)); err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(dir)
			ln, err := osproc.Listen("unix", filepath.Join(dir, "s"))
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			go func() {
				if conn, err := ln.Accept(); err == nil {
					serve(conn)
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
			if err != nil || strings.Contains(reply, `the answer"`) != tc.given {
				t.Errorf("%q, %v", reply, err)
			}
		})
	}
}

// Answer is a hub that has one answer to every tool.
func Answer(method string, _ json.RawMessage) (any, error, bool) {
	return proto.TextResult("the answer", false), nil, method == "mcp.call"
}
