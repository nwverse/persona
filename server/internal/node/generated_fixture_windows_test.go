//go:build windows

package node

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/osproc"
)

// A test node's generated Claude settings (writeNodeClaudeSettings) are what a Windows Claude start's PowerShell
// policy reads, as a running node's are. The policy itself still refuses a start whose settings file is gone (#32725).
func TestNodeFixtureClaudeSettingsFeedThePowerShellPolicy(t *testing.T) {
	if _, err := osproc.PowerShell(""); err != nil {
		t.Skipf("no PowerShell 7 for the policy: %v", err)
	}
	n, home := testNode(t)
	cwd := t.TempDir()
	for _, kind := range []string{"claude", "assistant"} {
		ours := filepath.Join(n.dir, kind+"-settings.json")
		generated := readSettings(t, ours)
		if generated["hooks"] == nil {
			t.Fatalf("%s: the fixture's settings have no hooks: %v", kind, generated)
		}
		path, err := claudePowerShellSettings(t.Context(), n.dir, ours, cwd, home)
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		withPolicy := readSettings(t, path)
		if !reflect.DeepEqual(withPolicy["hooks"], generated["hooks"]) || withPolicy["defaultShell"] != "powershell" {
			t.Fatalf("%s: policy settings %v", kind, withPolicy)
		}
		if env, _ := withPolicy["env"].(map[string]any); env[claudePowerShellToolEnv] != "1" {
			t.Fatalf("%s: policy env %v", kind, withPolicy["env"])
		}
	}
	ours := filepath.Join(n.dir, "claude-settings.json")
	if err := os.Remove(ours); err != nil {
		t.Fatal(err)
	}
	if _, err := claudePowerShellSettings(t.Context(), n.dir, ours, cwd, home); err == nil ||
		!strings.Contains(err.Error(), "cannot read Claude session settings") {
		t.Fatalf("a start without its settings file: %v", err)
	}
}
