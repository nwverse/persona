package node

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMemoryPurgeErasesProfileCopiesAndRecoveryPayloads(t *testing.T) {
	f := newOneMemoryNode(t)
	const name = "forgotten.md"
	for _, dir := range []string{f.shared, f.private, f.healthInDefaults} {
		writeNote(t, dir, name, "Removed memory", time.Time{})
		writeNote(t, dir, memoryIndexName, "- [Forgotten](forgotten.md)\n- [Kept](keep.md)\n", time.Time{})
		writeNote(t, dir, "keep.md", "Keep", time.Time{})
	}
	backup := filepath.Join(f.memoryMergeRoot(memoryKey(f.cwd)), "run", "before")
	writeNote(t, backup, name, "Historical memory", time.Time{})
	writeNote(t, backup, memoryIndexName, "- [Forgotten](forgotten.md)\n", time.Time{})
	receiptDir := f.memoryDreamReceiptsDir(f.cwd)
	writeNote(t, receiptDir, "old.json", `{"index":"[Forgotten](forgotten.md)"}`, time.Time{})
	out, err := f.assistantMemory(memoryOp{Op: "delete", Cwd: f.cwd, Name: name, PurgeID: "purge", PolicyEpoch: 2})
	if err != nil || out.(map[string]any)["verified"] != true {
		t.Fatalf("purge receipt: %v %v", out, err)
	}
	for _, dir := range []string{f.shared, f.private, backup} {
		if !noteMissing(dir, name) || strings.Contains(readNote(t, dir, memoryIndexName), name) {
			t.Fatalf("retained payload in %v", dir)
		}
	}
	if _, err := os.Stat(filepath.Join(receiptDir, "old.json")); !os.IsNotExist(err) {
		t.Fatalf("undo payload remains: %v", err)
	}
	if readNote(t, f.healthInDefaults, name) != "Removed memory" || readNote(t, f.shared, "keep.md") != "Keep" {
		t.Fatal("unrelated memory was changed")
	}
	if _, err := f.assistantMemory(memoryOp{Op: "list", Cwd: f.cwd}); err != nil || !noteMissing(f.shared, name) {
		t.Fatalf("profile merge revived a forgotten file: %v", err)
	}
}
