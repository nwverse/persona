package models

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestT3CodeClaudeTaskEntry(t *testing.T) {
	for name, entry := range map[string]TaskToolEntry{
		"shell launcher":   TaskEntry(StartAgent{Agent: "claude", Source: "zshrc"}, proto.EngineT3Code),
		"legacy launcher":  TaskEntry(StartAgent{Agent: "claude"}, proto.EngineT3Code),
		"runtime launcher": TaskEntry(StartAgent{Agent: "claude", Source: proto.EngineT3Code}, ""),
		"adopted":          AdoptedTaskEntry(proto.Session{Agent: "claude", Host: proto.EngineT3Code, SourceKind: proto.SourceRuntime}),
		"runtime":          AdoptedTaskEntry(proto.Session{Agent: "claude", SourceKind: proto.SourceRuntime, SourceInstanceID: proto.EngineT3Code}),
	} {
		if entry != TaskCLI {
			t.Errorf("%s: got %v, want CLI", name, entry)
		}
	}
	if entry := AdoptedTaskEntry(proto.Session{Agent: "codex", Host: proto.EngineT3Code, SourceKind: proto.SourceRuntime}); entry != NoTaskEntry {
		t.Errorf("Codex: %v", entry)
	}
}
