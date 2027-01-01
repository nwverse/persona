package codexdialog

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCodexTailStatFastPath(t *testing.T) {
	// 1. codexTail.read fast path skips re-reading settled unchanged file, reads new lines immediately.
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"session_meta"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	tail := (&Cards{}).tail("stat-fast-path", path)
	if !tail.read() || tail.cursor.Off() <= 0 {
		t.Fatalf("initial codexTail.read failed: off=%d", tail.cursor.Off())
	}
	prevOff := tail.cursor.Off()
	if !tail.read() || tail.cursor.Off() != prevOff {
		t.Fatalf("unchanged codexTail.read changed off %d -> %d", prevOff, tail.cursor.Off())
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"type":"event_msg","payload":{"type":"agent_message","message":"hi"}}` + "\n"); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
	if !tail.read() || tail.cursor.Off() <= prevOff {
		t.Fatalf("appended line not read by codexTail.read: off=%d prev=%d", tail.cursor.Off(), prevOff)
	}

}
