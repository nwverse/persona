package sessionops_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestAssistantWorkspaceWritesWithoutCard(t *testing.T) {
	n := startNode(t, nil)
	var cardMu sync.Mutex
	var cards int
	n.setOnRequest(func(_ context.Context, method string, _ json.RawMessage) (any, bool, error) {
		if method == "interaction.create" {
			cardMu.Lock()
			cards++
			cardMu.Unlock()
			yes := true
			return proto.Resolution{Allow: &yes}, true, nil
		}
		return nil, false, nil
	})
	n.configure()

	// Create a symlinked workspace dir alongside the real directory.
	root := t.TempDir()
	realDir := filepath.Join(root, ".persona-state", "assistant")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".persona-state", filepath.Join(root, ".persona")); err != nil {
		t.Skipf("symlink: %v", err)
	}
	configured := filepath.Join(root, ".persona", "assistant")
	outside := t.TempDir()

	installStartClaude(t, startClaudeScript)
	res := n.call("assistant.send", map[string]any{
		"launcher": "claude",
		"cwd":      configured,
		"text":     "hello",
	})
	if res.result == "" {
		t.Fatalf("assistant.send failed: %+v", res)
	}
	var started struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal([]byte(res.result), &started); err != nil || started.SessionID == "" {
		t.Fatalf("assistant.send result = %s (%v)", res.result, err)
	}
	n.until("assistant registered", func() bool {
		_, ok := n.node.Assistants().Current(started.SessionID)
		return ok
	})

	hookPath := filepath.Join(filepath.Dir(n.socket), "hook.sock")
	seq := 0
	call := func(tool, mode, path string) string {
		t.Helper()
		seq++
		input, _ := json.Marshal(map[string]any{"file_path": path, "content": "x"})
		raw, _ := json.Marshal(hookwire.Input{
			HookEventName:  "PermissionRequest",
			SessionID:      wireids.SessionID(started.SessionID),
			Cwd:            realDir,
			PermissionMode: mode,
			ToolName:       tool,
			ToolUseID:      hookwire.ToolUseID("toolu_ws" + strconv.Itoa(seq)),
			ToolInput:      hookwire.Payload(input),
		})
		resp, err := nodeclient.DialAt(n.ctx, hookPath, nodeclient.Request{
			Kind:    "hook",
			Input:   raw,
			Attempt: "a1",
		})
		if err != nil {
			t.Fatalf("hook.sock %s: %v", tool, err)
		}
		return string(resp)
	}
	cardCount := func() int {
		cardMu.Lock()
		defer cardMu.Unlock()
		return cards
	}

	for _, c := range []struct {
		name, tool, mode, path string
		card                   bool
	}{
		{"resolved path", "Write", "default", filepath.Join(realDir, "designs", "decision-rights.md"), false},
		{"linked path", "Write", "default", filepath.Join(configured, "designs", "b.md"), false},
		{"edit", "Edit", "default", filepath.Join(realDir, "notes.md"), false},
		{"read", "Read", "default", filepath.Join(configured, "notes.md"), false},
		{"outside", "Write", "default", filepath.Join(outside, "c.md"), true},
		{"its settings", "Write", "default", filepath.Join(realDir, ".claude", "settings.local.json"), true},
		{"plan mode", "Write", "plan", filepath.Join(realDir, "d.md"), true},
	} {
		before := cardCount()
		out := call(c.tool, c.mode, c.path)
		gotCards := cardCount() - before
		if c.card != (gotCards == 1) || gotCards > 1 {
			t.Fatalf("%s: %d cards, want card %v (resp=%s)", c.name, gotCards, c.card, out)
		}
		if !strings.Contains(out, `"behavior":"allow"`) {
			t.Fatalf("%s: not allowed: %s", c.name, out)
		}
		if strings.Contains(out, `"updatedInput"`) {
			t.Fatalf("%s: unmodified ordinary allow must omit redundant updatedInput: %s", c.name, out)
		}
	}
}

func TestGuestWorkspaceWriteStillAsks(t *testing.T) {
	const guestID = "88888888-8888-4888-8888-888888888888"
	root := t.TempDir()
	realDir := filepath.Join(root, ".persona-state", "assistant")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".persona-state", filepath.Join(root, ".persona")); err != nil {
		t.Skipf("symlink: %v", err)
	}
	configured := filepath.Join(root, ".persona", "assistant")

	n := startNodeWith(t, nil, map[string]any{
		guestID: map[string]any{"cwd": configured, "guest": []string{"ask_owner"}},
	})
	var cardMu sync.Mutex
	var cards int
	n.setOnRequest(func(_ context.Context, method string, _ json.RawMessage) (any, bool, error) {
		if method == "interaction.create" {
			cardMu.Lock()
			cards++
			cardMu.Unlock()
			yes := true
			return proto.Resolution{Allow: &yes}, true, nil
		}
		return nil, false, nil
	})
	n.configure()

	hookPath := filepath.Join(filepath.Dir(n.socket), "hook.sock")
	input, _ := json.Marshal(map[string]any{"file_path": filepath.Join(realDir, "a.md"), "content": "x"})
	raw, _ := json.Marshal(hookwire.Input{
		HookEventName:  "PermissionRequest",
		SessionID:      wireids.SessionID(guestID),
		Cwd:            realDir,
		PermissionMode: "default",
		ToolName:       "Write",
		ToolUseID:      "toolu_guest_ws",
		ToolInput:      hookwire.Payload(input),
	})
	if _, err := nodeclient.DialAt(n.ctx, hookPath, nodeclient.Request{Kind: "hook", Input: raw, Attempt: "g1"}); err != nil {
		t.Fatal(err)
	}
	cardMu.Lock()
	got := cards
	cardMu.Unlock()
	if got != 1 {
		t.Fatalf("guest workspace write cards = %d, want 1", got)
	}
}
