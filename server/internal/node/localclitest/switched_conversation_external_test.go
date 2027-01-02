//go:build !windows

package localclitest_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A conversation switched to Claude Code whose process ended before its first message still exists. session.info answers
// for it before it asks whether Claude Desktop deleted a session with no transcript: that check always ends in an error,
// which undid the switch. Every other session with no transcript still gets the check's answer.
func TestSwitchedConversationExistsBeforeItsFirstMessage(t *testing.T) {
	const (
		id      = "86730000-0000-4000-8000-000000000200"
		deleted = "86730000-0000-4000-8000-000000000201"
		unknown = "86730000-0000-4000-8000-000000000202"
	)
	app := t.TempDir()
	t.Cleanup(desktop.OverrideDirsForTest(func(string) []string { return []string{app} }))
	index := filepath.Join(app, "claude-code-sessions", "account", "org")
	write(t, filepath.Join(index, "local_active.json"),
		`{"sessionId":"local_active","cliSessionId":"86730000-0000-4000-8000-000000000203","title":"t","cwd":"/src/app"}`, 0o600)
	mark := func(id string) { write(t, filepath.Join(index, "deleted_"+id), "", 0o600) }
	mark(deleted)

	h := startWith(t, names[0], func(h *harness) map[string]any {
		return map[string]any{id: map[string]any{"launcher": "claude", "model": "sonnet", "cwd": filepath.Join(h.home, ".p", "assistant"),
			"segment_operation": "switch", "awaiting_first_message": true, "origin_known": true}}
	})
	ask := func(method string, params map[string]any) (map[string]any, string) {
		t.Helper()
		var out map[string]any
		err := h.ask(method, params, &out)
		var remote *rpc.Error
		if err != nil && !errors.As(err, &remote) {
			t.Fatalf("%s: %v", method, err)
		}
		if remote != nil {
			return nil, remote.Code
		}
		return out, ""
	}
	exists := func(what string, want bool) { // no process, so no list has it
		t.Helper()
		if out, code := ask("sessions.exists", map[string]any{"session_id": id}); code != "" || out["exists"] != want {
			t.Fatalf("%s: exists %v %s, want %v", what, out, code, want)
		}
	}
	info := func(what, id, want string) {
		t.Helper()
		out, code := ask("session.info", map[string]any{"session_id": id})
		if code != want || want == "" && (out["model"] != "sonnet" || out["assistant"] != true) {
			b, _ := json.Marshal(out)
			t.Fatalf("%s: got %s %q, want %q", what, b, code, want)
		}
	}

	exists("a switched conversation", true)
	info("a switched conversation", id, "")
	info("a session deleted in Claude Desktop", deleted, "conversation_deleted")
	info("a session nobody knows", unknown, proto.CodeNotFound)

	h.call("assistant.segment.retire", map[string]any{"session_id": id, "segment_epoch": 1}, nil)
	exists("a retired one", false)
	info("a retired one", id, proto.CodeNotFound)
	mark(id)
	info("a retired one deleted in Claude Desktop", id, "conversation_deleted")
	if err := os.Remove(filepath.Join(index, "deleted_"+id)); err != nil {
		t.Fatal(err)
	}
	h.call("assistant.segment.restore", map[string]any{"session_id": id, "segment_epoch": 1}, nil)
	exists("a restored one", true)
	info("a restored one", id, "")
}

// The same conversation on a launcher this computer can't identify yet: the manager's list does not name it. That is no
// answer, not "gone" or "deleted", which undid the switch and gave the first message to the engine switched from.
//
// said is what the node answered. TARGET marks this failure, and only by the exact answer each method gave with it.
// Anything else (no answer, a missing field, another refusal) is INCONCLUSIVE: neither this failure nor its fix.
func TestSwitchedConversationWhoseLauncherIsNotKnownYet(t *testing.T) {
	const (
		id           = "86730000-0000-4000-8000-000000000210"
		launcher     = "late-team"
		unidentified = "segment_launcher_unidentified"
	)
	app := t.TempDir()
	t.Cleanup(desktop.OverrideDirsForTest(func(string) []string { return []string{app} }))
	index := filepath.Join(app, "claude-code-sessions", "account", "org")
	write(t, filepath.Join(index, "local_active.json"),
		`{"sessionId":"local_active","cliSessionId":"86730000-0000-4000-8000-000000000213","title":"t","cwd":"/src/app"}`, 0o600)
	write(t, filepath.Join(index, "deleted_"+id), "", 0o600) // the mark that must not decide it
	h := startWith(t, names[0], func(h *harness) map[string]any {
		return map[string]any{id: map[string]any{"launcher": launcher, "model": "sonnet", "cwd": filepath.Join(h.home, ".p", "assistant"),
			"segment_operation": "switch", "awaiting_first_message": true, "origin_known": true}}
	})
	type said struct {
		answer map[string]any
		code   string // "": it answered, or it refused without a code
		words  string
		data   string
	}
	ask := func(method string, params map[string]any) said {
		t.Helper()
		params["session_id"] = id
		var out map[string]any
		err := h.ask(method, params, &out) // no process, so no list has it
		if err == nil {
			return said{answer: out}
		}
		var remote *rpc.Error
		if errors.Is(err, rpc.ErrClosed) || !errors.As(err, &remote) {
			t.Fatalf("INCONCLUSIVE: %s got no answer from the node: %v", method, err)
		}
		return said{code: remote.Code, words: remote.Message, data: string(remote.Data)}
	}

	for _, q := range []struct {
		method string
		params map[string]any
		target func(said) bool // the answer that is this failure
	}{
		{"sessions.exists", map[string]any{}, func(s said) bool {
			exists, there := s.answer["exists"].(bool)
			return there && !exists
		}},
		{"session.info", map[string]any{}, func(s said) bool {
			return s.code == "conversation_deleted"
		}},
		{"assistant.send", map[string]any{"resume_only": true, "text": "hello"}, func(s said) bool {
			return s.code == "" && s.data == "" && s.words == "conversation "+id+" is gone" // refused without a code
		}},
	} {
		got := ask(q.method, q.params)
		if got.code != unidentified {
			verdict := "INCONCLUSIVE"
			if q.target(got) {
				verdict = "TARGET"
			}
			t.Errorf("%s: %s of an empty segment whose launcher is not known yet answered %v, refused %q (%s) %s; want %s", verdict, q.method, got.answer, got.code, got.words, got.data, unidentified)
			continue
		}
		for _, inner := range []string{launcher, "probe", "exit status", "deadline"} {
			if strings.Contains(got.words+got.data, inner) {
				t.Errorf("%s passes on %q: %s %s", q.method, inner, got.words, got.data)
			}
		}
	}

	h.register(proto.ManagedLauncher{Name: launcher, BaseURL: "https://gw.example.com", Model: "sonnet"})
	if got := ask("sessions.exists", map[string]any{}); got.answer["exists"] != true {
		t.Errorf("sessions.exists once the launcher is named: %+v", got)
	}
	got := ask("session.info", map[string]any{})
	for key, want := range map[string]any{"session_id": id, "launcher": launcher, "model": "sonnet", "transcript_path": "", "assistant": true} {
		if got.answer[key] != want {
			t.Errorf("session.info once the launcher is named: %s is %v, want %v (%+v)", key, got.answer[key], want, got)
		}
	}
}
