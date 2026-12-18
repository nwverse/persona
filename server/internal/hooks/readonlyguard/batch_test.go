package readonlyguard

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/readonlycmd"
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
		if got := ReadToolMessages(tc.path, "session", tc.agent, tc.use).byUse[tc.use]; got != tc.want {
			t.Errorf("%s with agent %q: got %q, want %q", tc.use, tc.agent, got, tc.want)
		}
	}
}

func TestReadonlyRetryWithUnflushedClaudeToolCalls(t *testing.T) {
	dir := t.TempDir()
	parent := filepath.Join(dir, "session.jsonl")
	childDir := filepath.Join(dir, "session", "subagents")
	if err := os.MkdirAll(childDir, 0700); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(childDir, "agent-child.jsonl")
	const firstBatch = `{"type":"assistant","message":{"id":"batch-1","content":[{"type":"text"}]}}
`
	const firstCall = `{"type":"assistant","message":{"id":"batch-1","content":[{"type":"tool_use","id":"first"}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"first","is_error":true}]}}
`
	const siblingCall = `{"type":"assistant","message":{"id":"batch-1","content":[{"type":"tool_use","id":"sibling"}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"sibling","is_error":true}]}}
`
	const secondBatch = `{"type":"assistant","message":{"id":"batch-2","content":[{"type":"thinking"}]}}
`
	// A parent message cannot establish a new batch for a still-running child.
	if err := os.WriteFile(parent, []byte(secondBatch), 0600); err != nil {
		t.Fatal(err)
	}
	var turn Turn
	for _, tc := range []struct {
		use, transcript, input string
		stop                   bool
	}{
		{"first", firstBatch, `{"command":"find . -maxdepth 0 -fprint /dev/null"}`, false},
		{"sibling", firstBatch + firstCall, `{"command":"find . -maxdepth 1 -fprint /dev/null"}`, false},
		{"retry", firstBatch + firstCall + siblingCall + secondBatch, `{"command":"find . -maxdepth 2 -fprint /dev/null"}`, true},
	} {
		if err := os.WriteFile(child, []byte(tc.transcript), 0600); err != nil {
			t.Fatal(err)
		}
		messages := ReadToolMessages(parent, "session", "child", tc.use)
		if messages.byUse[tc.use] != "" {
			t.Fatalf("%s: the current tool call must still be unflushed", tc.use)
		}
		input := []byte(tc.input)
		verdict := readonlycmd.EvaluateForDispatch(input, dir, nil)
		if verdict.Allowed || verdict.Code != "deny_command_unproven" {
			t.Fatalf("%s: unexpected verdict %+v", tc.use, verdict)
		}
		key := RefusalKey("Bash", verdict, input)
		if stop, alert := turn.Refuse("child", tc.use, messages, key); stop != tc.stop || alert != tc.stop {
			t.Fatalf("%s: stop=%v alert=%v, want %v/%v", tc.use, stop, alert, tc.stop, tc.stop)
		}
		if tc.stop {
			if stop, alert := turn.Refuse("child", tc.use, messages, key); !stop || alert {
				t.Fatalf("%s replay: stop=%v alert=%v, want true/false", tc.use, stop, alert)
			}
		}
	}
}
