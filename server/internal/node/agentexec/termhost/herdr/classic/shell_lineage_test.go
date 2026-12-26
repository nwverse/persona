package classic

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHarmonyCodexUnderShell(t *testing.T) {
	// tool -> command shell -> Codex -> pane shell -> herdr
	for _, tc := range []struct {
		name string
		line []int
		want bool
	}{
		{"pane", []int{50, 40, 30, 20, 10}, true},
		{"outside", []int{50, 40, 30, 10}, false},
		{"plain shell", []int{50, 40, 20, 10}, false},
		{"another server", []int{50, 40, 30, 20, 11}, false},
		{"unreadable parent", []int{50, 40, 30, 20}, false},
		{"Codex above shell", []int{50, 20, 10, 30}, false},
		{"no kernel peer", nil, false},
	} {
		isCodex := func(pid int) bool { return pid == 30 }
		if got := programUnderShell(tc.line, 20, 10, []int{99}, isCodex); got != tc.want {
			t.Errorf("%s = %t", tc.name, got)
		}
		if programUnderShell(tc.line, 20, 10, []int{99, 20}, isCodex) {
			t.Errorf("%s accepted node ancestor", tc.name)
		}
	}
}

func TestHarmonyCodexExecutableIdentity(t *testing.T) {
	install := filepath.Join(t.TempDir(), "codex")
	impostor := filepath.Join(t.TempDir(), "codex")
	for _, path := range []string{install, impostor} {
		if err := os.WriteFile(path, []byte("fixture"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	info, err := os.Stat(install)
	if err != nil {
		t.Fatal(err)
	}
	if !sameProgramFile(info, install) || sameProgramFile(info, impostor) || sameProgramFile(info, "") {
		t.Fatal("require the installed executable even with identical names")
	}
}
