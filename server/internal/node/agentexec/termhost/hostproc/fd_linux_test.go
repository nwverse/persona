//go:build linux

package hostproc

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHasOpenFileWithAndHook(t *testing.T) {
	dir := t.TempDir()
	realFile := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(realFile, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "alias.jsonl")
	if err := os.Symlink(realFile, link); err != nil {
		t.Fatal(err)
	}
	stub := func(pid int) []string {
		if pid == 42 {
			return []string{realFile}
		}
		return nil
	}
	if !hasOpenFileWith(42, realFile, stub) {
		t.Fatal("expected exact open file match")
	}
	if !hasOpenFileWith(42, link, stub) {
		t.Fatal("expected symlink target match")
	}
	if hasOpenFileWith(42, filepath.Join(dir, "other.jsonl"), stub) {
		t.Fatal("unexpected match for unrelated file")
	}
	if hasOpenFileWith(0, realFile, stub) || hasOpenFileWith(42, "", stub) || hasOpenFileWith(42, realFile, nil) {
		t.Fatal("invalid inputs must return false")
	}

	restore := SetOpenFilesForTest(stub)
	defer restore()
	if !HasOpenFile(42, link) || HasOpenFile(99, realFile) {
		t.Fatal("SetOpenFilesForTest did not intercept HasOpenFile")
	}
}
