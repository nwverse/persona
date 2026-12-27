package prompts

import (
	"strings"
	"testing"
)

// A disabled local index must not disable the durable writer.
func TestPrimaryWriterPromptReachable(t *testing.T) {
	got := RenderAssistantClaudeMD(AssistantClaudeMD{AutoMemoryOff: true, PrimaryMemoryWriter: true})
	only := RenderAssistantClaudeMD(AssistantClaudeMD{PrimaryMemoryWriter: true})
	if !strings.Contains(only, "MEMORY.md") || !strings.Contains(only, "memory_remember") || !strings.Contains(only, "private") {
		t.Fatal("missing local index, durable writer or privacy boundary")
	}
	t.Logf("start.go combination: memory_remember=%v do-not-write=%v; writer only: memory_remember=%v",
		strings.Contains(got, "memory_remember"), strings.Contains(got, "Do not write memory: auto memory is off"), strings.Contains(only, "memory_remember"))
	if !strings.Contains(got, "memory_remember") || strings.Contains(got, "Do not write memory: auto memory is off") {
		t.Error("writer on, CLAUDE.md never mentions memory_remember")
	}
}
