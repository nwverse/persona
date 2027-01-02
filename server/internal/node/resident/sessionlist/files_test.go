package sessionlist

import (
	"os"
	"path/filepath"
	"testing"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
)

func TestListPassRefreshesScopePathsBetweenRounds(t *testing.T) {
	before, after := t.TempDir(), t.TempDir()
	link := filepath.Join(t.TempDir(), "root")
	if err := os.Symlink(before, link); err != nil {
		t.Fatal(err)
	}
	// A missing leaf uses the existing ancestor with its link followed.
	path := filepath.Join(link, "assistant")
	pass := NewFiles()
	calls := map[string]int{}
	pass.evalPath = func(path string) (string, error) {
		calls[path]++
		return filepath.EvalSymlinks(path)
	}
	first := nodeassistant.ScopePath(filepath.Join(before, "assistant"))
	if got := nodeassistant.ScopePathIn(path, pass.EvalSymlinks); got != first {
		t.Fatalf("scope path = %q, want %q", got, first)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(after, link); err != nil {
		t.Fatal(err)
	}
	if got := nodeassistant.ScopePathIn(path+string(filepath.Separator), pass.EvalSymlinks); got != first {
		t.Fatalf("scope path in the same pass = %q, want %q", got, first)
	}
	if got := pass.RealPath(path); got != first || calls[path] != 1 || calls[link] != 1 {
		t.Fatalf("real path = %q, want %q with one lookup each of the path and its parent, got %d and %d", got, first, calls[path], calls[link])
	}
	second := nodeassistant.ScopePath(filepath.Join(after, "assistant"))
	if got := nodeassistant.ScopePathIn(path, NewFiles().EvalSymlinks); got != second {
		t.Fatalf("scope path in a new pass = %q, want %q", got, second)
	}
}
