package readonlyguard

import (
	"os"
	"path/filepath"
	"testing"
)

func TestToolMessageFindsAssistantMessageAcrossTranscriptRows(t *testing.T) {
	dir := t.TempDir()
	parent := filepath.Join(dir, "session.jsonl")
	childDir := filepath.Join(dir, "session", "subagents")
	if err := os.MkdirAll(childDir, 0700); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(childDir, "agent-child.jsonl")
	if err := os.WriteFile(parent, []byte(`{"type":"assistant","message":{"id":"parent","content":[{"type":"tool_use","id":"use-0"}]}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	rows := `{"type":"assistant","message":{"id":"batch-1","content":[{"type":"tool_use","id":"use-1"}]}}
{"type":"assistant","message":{"id":"batch-1","content":[{"type":"tool_use","id":"use-2"}]}}
{"type":"user","message":{"id":"result","content":[{"type":"tool_result","tool_use_id":"use-2"}]}}
{"type":"assistant","message":{"id":"batch-2","content":[{"type":"tool_use","id":"use-3"}]}}
{"type":"assistant","message":{"id":"incomplete"`
	if err := os.WriteFile(child, []byte(rows), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ path, agent, use, want string }{
		{parent, "", "use-0", "parent"},
		{parent, "child", "use-1", "batch-1"},
		{parent, "child", "use-2", "batch-1"},
		{child, "agent-child", "use-3", "batch-2"},
		{parent, "child", "pending", ""},
		{parent, "", "use-1", ""},
	} {
		if got := ToolMessage(tc.path, "session", tc.agent, tc.use); got != tc.want {
			t.Errorf("%s with agent %q: got %q, want %q", tc.use, tc.agent, got, tc.want)
		}
	}
}
