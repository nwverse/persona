//go:build !windows

package sessionops_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestRemoteAgentMemoryRejectsFIFO(t *testing.T) {
	n, rp := assistantRuntime(t, "pac", "pac", map[string]bool{"remote_agent": true}, nil)
	b2AssistantHub(n)
	cwd := runtimeHomeDir()
	const sid = "pac-fifo-1"
	rp.setAnswer(func(method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": map[string]any{"session_id": sid, "cwd": cwd, "status": "idle"}}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	if rep := n.call("assistant.send", map[string]any{"launcher": "pac", "cwd": cwd, "text": "hello"}); rep.result == "" {
		t.Fatalf("assistant.send: %+v", rep)
	}
	var memoryDir string
	for _, raw := range rp.conn.asked("session.send") {
		var sent struct {
			MemoryDir string `json:"memory_dir"`
		}
		if err := json.Unmarshal([]byte(raw), &sent); err != nil {
			t.Fatal(err)
		}
		if sent.MemoryDir != "" {
			memoryDir = sent.MemoryDir
			break
		}
	}
	if memoryDir == "" {
		t.Fatal("runtime did not receive the memory directory")
	}
	if err := os.MkdirAll(memoryDir, 0o700); err != nil {
		t.Fatal(err)
	}
	fifoPath := filepath.Join(memoryDir, "fifo.md")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}

	call := func(tool string, args map[string]any) proto.ToolResult {
		t.Helper()
		rawArgs, _ := json.Marshal(args)
		var res proto.ToolResult
		if err := rp.conn.peer.Call(context.Background(), "mcp.call", map[string]any{
			"name": tool, "args": json.RawMessage(rawArgs), "session_id": sid, "assistant": true,
		}, &res); err != nil {
			t.Fatalf("mcp.call %s: %v", tool, err)
		}
		return res
	}

	if res := call("memory_read", map[string]any{"name": "fifo.md"}); !res.IsError || len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, "regular file") {
		t.Fatalf("expected FIFO memory_read to fail promptly with regular file error, got: %+v", res)
	}
	if res := call("memory_write", map[string]any{"name": "fifo.md", "content": "nope"}); !res.IsError || len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, "regular file") {
		t.Fatalf("expected FIFO memory_write to fail promptly with regular file error, got: %+v", res)
	}
}
