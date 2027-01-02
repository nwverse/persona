package assistant

import (
	"encoding/json"
	"path/filepath"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/proto"
)

type stubMemoryToolDeps struct {
	originInbox   bool
	isVisitor     bool
	isGuest       bool
	cwd           string
	autoMemoryOff bool
	mode          string
	memDir        string
	mu            sync.Mutex
	withDirCalls  int
}

func (s *stubMemoryToolDeps) OriginInbox(string) bool   { return s.originInbox }
func (s *stubMemoryToolDeps) IsVisitor(string) bool     { return s.isVisitor }
func (s *stubMemoryToolDeps) IsGuest(string) bool       { return s.isGuest }
func (s *stubMemoryToolDeps) RecordedCwd(string) string { return s.cwd }
func (s *stubMemoryToolDeps) AutoMemoryOff() bool       { return s.autoMemoryOff }
func (s *stubMemoryToolDeps) Mode(string) string        { return s.mode }
func (s *stubMemoryToolDeps) WithMemoryDir(_ string, fn func(dir string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.withDirCalls++
	fn(s.memDir)
}

func TestAssistantMemoryToolRoundTripInsideWithMemoryDir(t *testing.T) {
	root := t.TempDir()
	assistantCwd := filepath.Join(root, ".persona", "assistant")
	memDir := filepath.Join(root, "memory")

	deps := &stubMemoryToolDeps{
		cwd:    assistantCwd,
		memDir: memDir,
		mode:   proto.ModeDefault,
	}

	writeRes := AssistantMemoryTool(deps, MemoryWriteTool, "sess-1", json.RawMessage(`{"name":"MEMORY.md","content":"hello memory"}`))
	if writeRes.IsError {
		t.Fatalf("memory_write failed: %+v", writeRes)
	}
	readRes := AssistantMemoryTool(deps, MemoryReadTool, "sess-1", json.RawMessage(`{"name":"MEMORY.md"}`))
	if readRes.IsError || len(readRes.Content) != 1 || readRes.Content[0].Text != "hello memory" {
		t.Fatalf("memory_read = %+v, want hello memory", readRes)
	}
	if deps.withDirCalls != 2 {
		t.Fatalf("WithMemoryDir calls = %d, want 2", deps.withDirCalls)
	}
}

func TestAssistantMemoryToolInboxRefusalAndNameValidation(t *testing.T) {
	root := t.TempDir()
	assistantCwd := filepath.Join(root, ".persona", "assistant")

	inboxDeps := &stubMemoryToolDeps{originInbox: true, cwd: assistantCwd}
	res := AssistantMemoryTool(inboxDeps, MemoryWriteTool, "sess-inbox", json.RawMessage(`{"name":"MEMORY.md","content":"x"}`))
	if !res.IsError || len(res.Content) != 1 || res.Content[0].Text != hooks.InboxMemoryWriteRefusal {
		t.Fatalf("inbox refusal = %+v, want %q", res, hooks.InboxMemoryWriteRefusal)
	}

	badNameDeps := &stubMemoryToolDeps{cwd: assistantCwd, memDir: filepath.Join(root, "memory")}
	badRes := AssistantMemoryTool(badNameDeps, MemoryReadTool, "sess-1", json.RawMessage(`{"name":"../escape.md"}`))
	if !badRes.IsError {
		t.Fatalf("expected invalid filename error, got %+v", badRes)
	}
	if badNameDeps.withDirCalls != 0 {
		t.Fatalf("WithMemoryDir called %d times on invalid filename, want 0", badNameDeps.withDirCalls)
	}
}
