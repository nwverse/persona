package sessionops_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
)

// A new profile must have the existing opt-in hook before Claude's first
// startup. Other hooks and settings never leak into the private profile.
func TestAssistantNewProfileSeedsBypassHook(t *testing.T) {
	const snapshot = `case " $* " in
  *" --session-id "*) cp "$CLAUDE_CONFIG_DIR/settings.json" "$CLI_FAKE_DIR/first-settings" || exit 1 ;;
esac
`
	f := startRecoveryCLI(t, recordtest.Row{}, snapshot+recoveryReply)
	source := filepath.Join(os.Getenv("HOME"), ".claude")
	if err := os.MkdirAll(source, 0o700); err != nil {
		t.Fatal(err)
	}
	command := "'/opt/extension/0.2.30/bin/agent-bypass-allow' hook --config-dir '" + source + "' --data '/tmp/extension data' --persona-extension=claude-bypass-allow"
	settings := map[string]any{
		"env":         map[string]any{"DO_NOT_COPY": "yes"},
		"permissions": map[string]any{"defaultMode": "plan"},
		"hooks": map[string]any{"PermissionRequest": []any{
			map[string]any{"matcher": "Bash", "hooks": []any{
				map[string]any{"type": "command", "command": command, "timeout": 10},
				map[string]any{"type": "command", "command": "unrelated-hook", "timeout": 2},
			}},
			map[string]any{"matcher": "Write", "hooks": []any{
				map[string]any{"type": "command", "command": "another-unrelated-hook", "timeout": 2},
			}},
		}},
	}
	body, _ := json.MarshalIndent(settings, "", "  ")
	sourcePath := filepath.Join(source, "settings.json")
	if err := os.WriteFile(sourcePath, append(body, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(sourcePath)
	f.idle(f.send("", "claude", "hello"))

	profilePath := filepath.Join(f.data(), "profiles", "claude", "settings.json")
	raw, err := os.ReadFile(profilePath)
	if err != nil {
		t.Fatalf("new assistant profile has no startup hook: %v", err)
	}
	if f.file("first-settings") != string(raw) {
		t.Fatal("the first CLI start did not see the seeded settings")
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["hooks"] == nil {
		t.Fatalf("profile copied unrelated settings: %s", raw)
	}
	groups := got["hooks"].(map[string]any)["PermissionRequest"].([]any)
	if len(groups) != 1 {
		t.Fatalf("profile copied unrelated groups: %s", raw)
	}
	hooks := groups[0].(map[string]any)["hooks"].([]any)
	if len(hooks) != 1 {
		t.Fatalf("mixed group was not reduced to the tagged entry: %s", raw)
	}
	entry := hooks[0].(map[string]any)
	if entry["command"] != command || entry["timeout"] != float64(10) {
		t.Fatalf("tagged entry changed: %+v", entry)
	}
	after, _ := os.ReadFile(sourcePath)
	if string(after) != string(before) {
		t.Fatal("source settings were modified")
	}
}
