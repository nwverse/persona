//go:build !windows

package planstarttest_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/internal/kb/kbdocadapt/markdown"
)

func TestManagedMemoryDisablesClaudeAutoMemory(t *testing.T) {
	h := newVisitorNodeHarness(t, "", nil)
	cwd := filepath.Join(h.dir, "assistant")
	const name = "note.md"
	const note = "Owner note.\n"
	if _, err := h.call("assistant.memory", map[string]any{
		"op": "write", "cwd": cwd, "name": name, "content": note,
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := h.call("assistant.memory", map[string]any{"op": "list", "cwd": cwd})
	if err != nil {
		t.Fatal(err)
	}
	var memory struct {
		Dir string `json:"dir"`
	}
	if err := json.Unmarshal(raw, &memory); err != nil || memory.Dir == "" {
		t.Fatalf("memory directory: %q, %v", memory.Dir, err)
	}
	store := markdown.NewMarkdownAdapter(memory.Dir)
	if _, err := store.Import(t.Context(), kbdoc.MarkdownImport{Online: true}); err != nil {
		t.Fatal(err)
	}

	if _, err := h.call("assistant.send", map[string]any{
		"new_session_id": "44444444-4444-4444-8444-444444444444",
		"cwd":            cwd, "launcher": "claude", "text": "Hello",
		"origin": "user", "origin_known": true,
	}); err != nil {
		t.Fatal(err)
	}
	inv := h.waitInvocations(1)[0]
	if got := inv.env["CLAUDE_CODE_DISABLE_AUTO_MEMORY"]; got != "1" {
		t.Errorf("Claude process env CLAUDE_CODE_DISABLE_AUTO_MEMORY = %q, want 1", got)
	}
	settingsEnv, _ := inv.settings["env"].(map[string]any)
	if dir, ok := inv.settings["autoMemoryDirectory"]; ok || settingsEnv["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] != "1" {
		t.Errorf("managed memory settings: autoMemoryDirectory = %v, CLAUDE_CODE_DISABLE_AUTO_MEMORY = %v",
			dir, settingsEnv["CLAUDE_CODE_DISABLE_AUTO_MEMORY"])
	}
	path := filepath.Join(memory.Dir, name)
	if got, err := os.ReadFile(path); err != nil || string(got) != note {
		t.Errorf("original memory path = %q, %v, want %q", got, err, note)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o222 != 0 {
		t.Errorf("original memory path has write permissions: %o", info.Mode().Perm())
	}
}
