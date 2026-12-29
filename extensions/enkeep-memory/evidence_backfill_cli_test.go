package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestEvidenceBackupWholeDirectoryRestoreAndIntegrity(t *testing.T) {
	parent := t.TempDir()
	stateDir := filepath.Join(parent, "state")
	if err := os.MkdirAll(filepath.Join(stateDir, "ledger"), 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{
		"state.json":               []byte(`{"version":5}`),
		"ledger/ledger-state.json": []byte(`{"rules":{}}`),
	}
	for rel, body := range files {
		if err := os.WriteFile(filepath.Join(stateDir, rel), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	backupRoot := filepath.Join(parent, "backup")
	backupState := filepath.Join(backupRoot, "state")
	if err := copyDirectory(stateDir, backupState); err != nil {
		t.Fatal(err)
	}
	if err := writeTreeSHA256(backupState, filepath.Join(backupRoot, "files.sha256")); err != nil {
		t.Fatal(err)
	}

	// Mutate the live directory, then restore in one step.
	if err := os.WriteFile(filepath.Join(stateDir, "state.json"), []byte(`{"version":5,"changed":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "extra-file"), []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := restoreEvidenceBackup(stateDir, backupRoot, false); err != nil {
		t.Fatal(err)
	}
	for rel, want := range files {
		got, err := os.ReadFile(filepath.Join(stateDir, rel))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("restored %s = %q err=%v", rel, got, err)
		}
	}
	if _, err := os.Stat(filepath.Join(stateDir, "extra-file")); !os.IsNotExist(err) {
		t.Fatalf("extra file survived restore: %v", err)
	}

	// A second restore remains valid and idempotent in content.
	if err := restoreEvidenceBackup(stateDir, backupRoot, false); err != nil {
		t.Fatal(err)
	}

	// A changed backup fails checksum verification before touching live state.
	if err := os.WriteFile(filepath.Join(backupState, "state.json"), []byte(`{"version":5,"tampered":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := restoreEvidenceBackup(stateDir, backupRoot, false); err == nil {
		t.Fatal("tampered backup restored without error")
	}
}

func TestEvidenceRestoreCopyFailureLeavesLiveStateUntouched(t *testing.T) {
	parent := t.TempDir()
	stateDir := filepath.Join(parent, "state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	want := []byte(`{"version":5,"live":true}`)
	if err := os.WriteFile(filepath.Join(stateDir, "state.json"), want, 0o600); err != nil {
		t.Fatal(err)
	}
	backupRoot := filepath.Join(parent, "backup")
	backupState := filepath.Join(backupRoot, "state")
	if err := copyDirectory(stateDir, backupState); err != nil {
		t.Fatal(err)
	}
	if err := writeTreeSHA256(backupState, filepath.Join(backupRoot, "files.sha256")); err != nil {
		t.Fatal(err)
	}

	oldCopy := copyDirectoryForEvidenceRestore
	copyDirectoryForEvidenceRestore = func(_, _ string) error { return errors.New("staged copy failed") }
	t.Cleanup(func() { copyDirectoryForEvidenceRestore = oldCopy })
	if err := restoreEvidenceBackup(stateDir, backupRoot, false); err == nil {
		t.Fatal("restore succeeded despite staged copy failure")
	}
	got, err := os.ReadFile(filepath.Join(stateDir, "state.json"))
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("live state changed: %q err=%v", got, err)
	}
}

func TestEvidenceBackupPathMustStayOutsideState(t *testing.T) {
	state := t.TempDir()
	if err := ensureOutsideState(state, filepath.Join(state, "backup")); err == nil {
		t.Fatal("backup inside state accepted")
	}
	if err := ensureOutsideState(state, state+".backup"); err != nil {
		t.Fatalf("sibling backup rejected: %v", err)
	}
}
