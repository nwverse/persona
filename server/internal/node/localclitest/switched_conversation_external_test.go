//go:build !windows

package localclitest_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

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
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		var out map[string]any
		err := h.manager.Call(ctx, method, params, &out)
		var remote *rpc.Error
		if err != nil && !errors.As(err, &remote) {
			t.Fatalf("%s: %v", method, err)
		}
		if remote != nil {
			return nil, remote.Code
		}
		return out, ""
	}
	exists := func(what string, want bool) {
		t.Helper()
		ask("sessions.list", map[string]any{}) // no process, so no list has it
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
