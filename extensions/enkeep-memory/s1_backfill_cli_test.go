package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func writeSynthS1State(t *testing.T, dir string, withCold bool) string {
	t.Helper()
	stStore, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	stStore.Lock()
	entries := []*entry.Entry{
		{
			ID: "e-synth-hot-1", Status: "active", First: "2026-12-01", Last: "2026-12-18",
			Text: "synthetic hot entry",
			Evidence: []entry.Evidence{
				{Source: entry.SrcAssistant, Ref: "chats/persona-synth-main", Day: "2026-12-02", N: 1, Role: "user", Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman},
				{Source: entry.SrcAssistant, Ref: "chats/persona-synth-main", Day: "2026-12-18", N: 2, Role: "user", Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman},
			},
		},
		{
			ID: "e-synth-cold-1", Status: "stable", First: "2026-11-01", Last: "2026-11-02",
			Text: "synthetic cold entry",
			Evidence: []entry.Evidence{
				{Source: entry.SrcAssistant, Ref: "agents/host-a/synth-agent-1", Day: "2026-11-01", N: 1, Role: "user", SessionClass: ""},
				{Source: entry.SrcAssistant, Ref: "chats/persona-synth-sup", Day: "2026-11-02", N: 3, Role: "user", Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman},
			},
		},
	}
	for _, e := range entries {
		stStore.PutNewEntry(e)
	}
	if err := stStore.Save(); err != nil {
		stStore.Unlock()
		t.Fatalf("Save: %v", err)
	}
	if withCold {
		stStore.SetColdKeep(func(st *store.State) map[string]bool { return map[string]bool{"e-synth-hot-1": true} })
		if err := stStore.Retier("2026-12-20"); err != nil {
			stStore.Unlock()
			t.Fatalf("Retier: %v", err)
		}
	}
	stStore.Unlock()
	if err := stStore.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	inputRows := []store.S1BackfillRow{
		{EntryID: "e-synth-hot-1", EvidenceIndex: 0, Ref: "chats/persona-synth-main", Day: "2026-12-02", Turn: 1, ExpectedOldClass: entry.SessionDirectHuman, Verdict: store.S1VerdictUnverified, Reason: "pre_cutoff_unverified", Location: "seg-hot:10"},
		{EntryID: "e-synth-hot-1", EvidenceIndex: 1, Ref: "chats/persona-synth-main", Day: "2026-12-18", Turn: 2, ExpectedOldClass: entry.SessionDirectHuman, Verdict: store.S1VerdictOwner, Reason: "post_cutoff_verified", Location: "seg-hot:88"},
		{EntryID: "e-synth-cold-1", EvidenceIndex: 0, Ref: "agents/host-a/synth-agent-1", Day: "2026-11-01", Turn: 1, ExpectedOldClass: "", Verdict: store.S1VerdictNonOwner, Reason: "agents_ref"},
		{EntryID: "e-synth-cold-1", EvidenceIndex: 1, Ref: "chats/persona-synth-sup", Day: "2026-11-02", Turn: 3, ExpectedOldClass: entry.SessionDirectHuman, Verdict: store.S1VerdictNonOwner, Reason: "sender_tool_proven", Location: "seg-cold:5"},
	}
	var buf bytes.Buffer
	for _, r := range inputRows {
		b, _ := json.Marshal(r)
		buf.Write(b)
		buf.WriteByte('\n')
	}
	inputPath := filepath.Join(t.TempDir(), "s1-input.jsonl")
	if err := os.WriteFile(inputPath, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write input: %v", err)
	}
	return inputPath
}

func TestRunS1BackfillCLI_DryRunApplyIdempotentAndByteExactRollback(t *testing.T) {
	for _, withCold := range []bool{false, true} {
		name := "unsplit"
		if withCold {
			name = "hot_and_cold_tier"
		}
		t.Run(name, func(t *testing.T) {
			stateDir := t.TempDir()
			inputPath := writeSynthS1State(t, stateDir, withCold)

			beforeFiles, err := store.TrackedStateFiles(stateDir)
			if err != nil {
				t.Fatalf("TrackedStateFiles before: %v", err)
			}
			if withCold {
				if _, ok := beforeFiles["cold/manifest.json"]; !ok {
					t.Fatalf("expected cold/manifest.json in beforeFiles, got keys=%v", beforeFiles)
				}
			}

			// 1. Default mode is read-only dry-run: 0 disk writes, exact before/after manifest.
			var out bytes.Buffer
			dryRep, err := RunS1BackfillCLI(S1BackfillCLIOptions{
				StateDir:  stateDir,
				InputPath: inputPath,
				JSON:      true,
				Out:       &out,
			})
			if err != nil {
				t.Fatalf("dry-run failed: %v", err)
			}
			if !dryRep.DryRun || dryRep.Written || dryRep.Plan == nil || dryRep.Plan.RowsToChange != 3 || dryRep.Plan.RowsAlreadyAtTarget != 1 {
				t.Fatalf("unexpected dry-run report: %+v", dryRep)
			}
			afterDryFiles, err := store.TrackedStateFiles(stateDir)
			if err != nil {
				t.Fatalf("TrackedStateFiles after dry-run: %v", err)
			}
			if len(afterDryFiles) != len(beforeFiles) {
				t.Fatalf("dry-run modified tracked files: before=%d after=%d", len(beforeFiles), len(afterDryFiles))
			}
			for k, v := range beforeFiles {
				if afterDryFiles[k] != v {
					t.Fatalf("dry-run modified file %s", k)
				}
			}

			// 2. Apply writes changes + signed journal + byte-exact backup.
			journalPath := filepath.Join(t.TempDir(), "s1-journal.json")
			applyRep, err := RunS1BackfillCLI(S1BackfillCLIOptions{
				StateDir:    stateDir,
				InputPath:   inputPath,
				JournalPath: journalPath,
				Apply:       true,
				JSON:        true,
				Out:         &bytes.Buffer{},
			})
			if err != nil {
				t.Fatalf("apply failed: %v", err)
			}
			if applyRep.DryRun || !applyRep.Written || applyRep.AlreadyApplied || applyRep.JournalPath != journalPath {
				t.Fatalf("unexpected apply report: %+v", applyRep)
			}

			// Verify both hot and cold S1 rows persisted with exact target classes.
			stAfter, err := store.Load(filepath.Join(stateDir, "state.json"))
			if err != nil {
				t.Fatalf("Load after apply: %v", err)
			}
			if got := stAfter.Entries["e-synth-hot-1"].Evidence[0].SessionClass; got != "" {
				t.Fatalf("hot-1[0] class=%q want empty", got)
			}
			if got := stAfter.Entries["e-synth-hot-1"].Evidence[1].SessionClass; got != entry.SessionDirectHuman {
				t.Fatalf("hot-1[1] class=%q want direct_human", got)
			}
			if got := stAfter.Entries["e-synth-cold-1"].Evidence[0].SessionClass; got != entry.SessionDispatchedTask {
				t.Fatalf("cold-1[0] class=%q want dispatched_task", got)
			}
			if got := stAfter.Entries["e-synth-cold-1"].Evidence[1].SessionClass; got != entry.SessionDispatchedTask {
				t.Fatalf("cold-1[1] class=%q want dispatched_task", got)
			}

			// 3. Re-running -apply is idempotent (0 writes, exact same files on disk).
			postApplyFiles, err := store.TrackedStateFiles(stateDir)
			if err != nil {
				t.Fatalf("TrackedStateFiles post-apply: %v", err)
			}
			reRep, err := RunS1BackfillCLI(S1BackfillCLIOptions{
				StateDir:  stateDir,
				InputPath: inputPath,
				Apply:     true,
				Out:       &bytes.Buffer{},
			})
			if err != nil {
				t.Fatalf("second apply failed: %v", err)
			}
			if !reRep.AlreadyApplied || reRep.Written || reRep.Plan.RowsToChange != 0 {
				t.Fatalf("second apply not idempotent: %+v", reRep)
			}
			postRerunFiles, _ := store.TrackedStateFiles(stateDir)
			if len(postRerunFiles) != len(postApplyFiles) {
				t.Fatalf("idempotent re-run changed file count")
			}
			for k, v := range postApplyFiles {
				if postRerunFiles[k] != v {
					t.Fatalf("idempotent re-run modified %s", k)
				}
			}

			// 4. Rollback dry-run touches 0 bytes.
			rbDry, err := RunS1BackfillCLI(S1BackfillCLIOptions{
				StateDir:     stateDir,
				RollbackPath: journalPath,
				Out:          &bytes.Buffer{},
			})
			if err != nil || !rbDry.DryRun || rbDry.Written || rbDry.Rollback == nil || rbDry.Rollback.FilesRestored == 0 {
				t.Fatalf("rollback dry-run unexpected: rep=%+v err=%v", rbDry, err)
			}

			// 5. Rollback -apply restores every tracked file byte-for-byte.
			rbApply, err := RunS1BackfillCLI(S1BackfillCLIOptions{
				StateDir:     stateDir,
				RollbackPath: journalPath,
				Apply:        true,
				Out:          &bytes.Buffer{},
			})
			if err != nil || !rbApply.Written || rbApply.Rollback.AlreadyRolledBack {
				t.Fatalf("rollback apply failed: rep=%+v err=%v", rbApply, err)
			}
			restoredFiles, err := store.TrackedStateFiles(stateDir)
			if err != nil {
				t.Fatalf("TrackedStateFiles after rollback: %v", err)
			}
			if len(restoredFiles) != len(beforeFiles) {
				t.Fatalf("byte-exact rollback file count mismatch: got=%d want=%d", len(restoredFiles), len(beforeFiles))
			}
			for k, want := range beforeFiles {
				got, ok := restoredFiles[k]
				if !ok || got.SHA256 != want.SHA256 || got.Size != want.Size {
					t.Fatalf("file %s not byte-exact restored: got=%+v want=%+v", k, got, want)
				}
			}

			// 6. Second rollback is idempotent no-op.
			rbAgain, err := RunS1BackfillCLI(S1BackfillCLIOptions{
				StateDir:     stateDir,
				RollbackPath: journalPath,
				Apply:        true,
				Out:          &bytes.Buffer{},
			})
			if err != nil || rbAgain.Written || !rbAgain.Rollback.AlreadyRolledBack {
				t.Fatalf("second rollback not idempotent: rep=%+v err=%v", rbAgain, err)
			}
		})
	}
}

func TestRunS1BackfillCLI_SnapshotLiveMismatchRejectsWholeBatch(t *testing.T) {
	stateDir := t.TempDir()
	inputPath := writeSynthS1State(t, stateDir, false)

	// Introduce live drift: add a new S1 row not in inputPath.
	stStore, err := store.Open(stateDir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	stStore.Lock()
	stStore.PutNewEntry(&entry.Entry{
		ID:       "e-synth-live-new",
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/persona-synth-new", Day: "2026-12-21", Role: "user", SessionClass: entry.SessionDirectHuman}},
	})
	if err := stStore.Save(); err != nil {
		stStore.Unlock()
		t.Fatalf("Save drift: %v", err)
	}
	stStore.Unlock()
	_ = stStore.Close()

	beforeFiles, err := store.TrackedStateFiles(stateDir)
	if err != nil {
		t.Fatalf("TrackedStateFiles before: %v", err)
	}
	journalPath := filepath.Join(t.TempDir(), "should-not-exist.json")

	_, err = RunS1BackfillCLI(S1BackfillCLIOptions{
		StateDir:    stateDir,
		InputPath:   inputPath,
		JournalPath: journalPath,
		Apply:       true,
		Out:         &bytes.Buffer{},
	})
	if err == nil || !strings.Contains(err.Error(), "whole-batch rejected") {
		t.Fatalf("expected whole-batch rejection, got %v", err)
	}
	if _, statErr := os.Stat(journalPath); !os.IsNotExist(statErr) {
		t.Fatalf("journal should not be created on rejected batch")
	}
	afterFiles, _ := store.TrackedStateFiles(stateDir)
	for k, want := range beforeFiles {
		if afterFiles[k] != want {
			t.Fatalf("rejected batch modified file %s", k)
		}
	}
}

func TestRunS1BackfillCLI_LiveDriftAfterApplyRefusesRollback(t *testing.T) {
	stateDir := t.TempDir()
	inputPath := writeSynthS1State(t, stateDir, false)
	journalPath := filepath.Join(t.TempDir(), "s1-journal.json")

	if _, err := RunS1BackfillCLI(S1BackfillCLIOptions{
		StateDir:    stateDir,
		InputPath:   inputPath,
		JournalPath: journalPath,
		Apply:       true,
		Out:         &bytes.Buffer{},
	}); err != nil {
		t.Fatalf("apply failed: %v", err)
	}

	// Simulate post-apply live write.
	stStore, err := store.Open(stateDir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	stStore.Lock()
	stStore.PutNewEntry(&entry.Entry{ID: "e-synth-after-apply", Text: "post apply live write"})
	if err := stStore.Save(); err != nil {
		stStore.Unlock()
		t.Fatalf("Save post-apply write: %v", err)
	}
	stStore.Unlock()
	_ = stStore.Close()

	driftedFiles, _ := store.TrackedStateFiles(stateDir)
	if _, err := RunS1BackfillCLI(S1BackfillCLIOptions{
		StateDir:     stateDir,
		RollbackPath: journalPath,
		Apply:        true,
		Out:          &bytes.Buffer{},
	}); err == nil || !strings.Contains(err.Error(), "drifted") {
		t.Fatalf("expected rollback refusal on post-apply drift, got %v", err)
	}
	afterRefusalFiles, _ := store.TrackedStateFiles(stateDir)
	for k, want := range driftedFiles {
		if afterRefusalFiles[k] != want {
			t.Fatalf("refused rollback modified file %s", k)
		}
	}
}
