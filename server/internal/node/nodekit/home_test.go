package nodekit

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHomeSpellingAndAgentProgram(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "data", "home", "u")
	if err := os.MkdirAll(filepath.Join(real, ".persona", "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home", "u")
	if err := os.MkdirAll(filepath.Dir(home), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, home); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(real, ".persona", "bin", "personad")
	if err := os.WriteFile(exe, []byte("binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(home, ".persona", "bin", "personad")
	realHome := func(h string) string {
		resolved, err := filepath.EvalSymlinks(h)
		if err != nil || resolved == filepath.Clean(h) {
			return ""
		}
		return resolved
	}
	if got := HomeSpelling(exe, home, realHome); got != want {
		t.Fatalf("HomeSpelling = %q, want %q", got, want)
	}
	if got := AgentProgram(exe, home, filepath.Join(home, ".persona"),
		func(p, h string) string { return HomeSpelling(p, h, realHome) }); got != want {
		t.Fatalf("AgentProgram = %q, want %q", got, want)
	}
}
