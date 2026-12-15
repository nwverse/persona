package node

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// writeNodeClaudeSettings gives a test node in dir the Claude settings files a running node writes at startup
// (claude-settings.json and assistant-settings.json, from writeGeneratedConfig's own generator). A Claude start
// names them as its --settings, and on Windows it reads them to add the PowerShell policy and stops when they cannot
// be read (claudePowerShellSettings), so without them every Claude start of a fixture stopped there (#32725). Only
// the settings files: with the hooks plugins as well, a start would load the plugin instead, which the start tests
// do not expect. Only on Windows: elsewhere nothing reads them before Claude does, and the fixtures keep the state
// the tests were written against. A test that moves its node to another directory calls it again.
func writeNodeClaudeSettings(t testing.TB, dir, bin string) {
	t.Helper()
	if runtime.GOOS != "windows" {
		return
	}
	files, err := generatedFiles(bin, dir, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if f.Group != "claude-settings.json" && f.Group != "assistant-settings.json" {
			continue
		}
		path := filepath.Join(dir, f.Rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, f.Content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
