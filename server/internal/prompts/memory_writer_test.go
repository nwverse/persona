package prompts

import (
	"strings"
	"testing"
)

// start.go:93 sets AutoMemoryOff whenever PrimaryMemoryWriter is set.
func TestPrimaryWriterPromptReachable(t *testing.T) {
	got := RenderAssistantClaudeMD(AssistantClaudeMD{AutoMemoryOff: true, PrimaryMemoryWriter: true})
	only := RenderAssistantClaudeMD(AssistantClaudeMD{PrimaryMemoryWriter: true})
	t.Logf("start.go combination: memory_remember=%v do-not-write=%v; writer only: memory_remember=%v",
		strings.Contains(got, "memory_remember"), strings.Contains(got, "Do not write memory: auto memory is off"), strings.Contains(only, "memory_remember"))
	if !strings.Contains(got, "memory_remember") || strings.Contains(got, "Do not write memory: auto memory is off") {
		t.Error("writer on, CLAUDE.md never mentions memory_remember")
	}
}
