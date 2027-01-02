package metadata

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A Codex rollout of the assistant starts with tens of KB of instructions: the first prompt (the title until Codex
// names the thread) is past the first 32 KB.
func TestQuickMetaFindsAFirstPromptPastLongInstructions(t *testing.T) {
	const testThread = "01a19300-7e92-7073-9bb8-d2ad3126f328"
	path := filepath.Join(t.TempDir(), "rollout-2026-11-01T01-27-25-"+testThread+".jsonl")
	big := strings.Repeat("x", 70*1024)
	lines := []string{
		`{"timestamp":"2026-11-01T00:00:00Z","type":"session_meta","payload":{"id":"` + testThread + `","cwd":"/home/me/.persona/assistant"}}`,
		`{"timestamp":"2026-11-01T00:00:00Z","type":"response_item","payload":{"type":"message","role":"developer","content":[{"type":"input_text","text":"` + big + `"}]}}`,
		`{"timestamp":"2026-11-01T00:00:01Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u1","content":[{"type":"text","text":"今天有什么会"}]}}}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(path)
	if m := Read(path, st); m.Tail().First != "今天有什么会" {
		t.Fatalf("first prompt %q", m.Tail().First)
	}
}
