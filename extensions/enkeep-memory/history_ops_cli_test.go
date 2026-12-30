package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/history"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const opsTestSecretMarker = "SYNTH_PRIVATE_BODY_DO_NOT_LEAK_43170"

func buildReplayApplyFixture(t *testing.T) (dir string, ids map[string]string) {
	t.Helper()
	dir = t.TempDir()
	hs, err := history.Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	rawAnswer := `{
  "summary": [],
  "observations": [
    {
      "facet": "world",
      "type": "fact",
      "text": "Replay new observation ` + opsTestSecretMarker + `",
      "kind": "state",
      "ctx": "real",
      "evidence": [{"n": 1, "quote": "Quote new ` + opsTestSecretMarker + `", "speaker": "Me"}]
    },
    {
      "facet": "world",
      "type": "fact",
      "text": "Replay merge observation",
      "kind": "state",
      "ctx": "real",
      "evidence": [{"n": 2, "quote": "Quote merge", "speaker": "Me"}]
    },
    {
      "facet": "world",
      "type": "fact",
      "text": "Replay deleted observation",
      "kind": "state",
      "ctx": "real",
      "evidence": [{"n": 3, "quote": "Quote deleted", "speaker": "Me"}]
    },
    {
      "facet": "world",
      "type": "fact",
      "text": "Replay rejected observation",
      "kind": "state",
      "ctx": "real",
      "evidence": [{"n": 4, "quote": "Quote rejected", "speaker": "Me"}]
    },
    {
      "facet": "world",
      "type": "fact",
      "text": "Replay user edited observation",
      "kind": "state",
      "ctx": "real",
      "evidence": [{"n": 5, "quote": "Quote edited", "speaker": "Me"}]
    }
  ],
  "facts": [
    {
      "claim": "Replay new fact ` + opsTestSecretMarker + `",
      "about": "projects/synth-proj",
      "when": "2025-06",
      "kind": "status",
      "moment": "task_start",
      "impact": "Affects synthetic test schedule",
      "domain": "work",
      "confidence": "high",
      "evidence": [{"n": 6, "quote": "Fact quote ` + opsTestSecretMarker + `", "speaker": "Me"}]
    }
  ]
}`

	item := history.QueueItem{
		Chat: "synth-replay-chat", Day: "2025-06-15", Fingerprint: "fp-replay-1",
		Era: history.EraHistory, Source: "synth-im", Batch: "replay-ops-test",
	}
	ak := history.ArchiveKeyFor(item.Chat, item.Day, item.Fingerprint)
	if err := hs.ExtractDone().Append(history.ExtractDoneRecord{
		Key: history.QueueKey(item.Chat, item.Day, item.Fingerprint),
		Chat: item.Chat, Day: item.Day, Fingerprint: item.Fingerprint,
		Mode: "shadow", At: "2026-12-01T00:00:00Z", Month: "2025-06",
		ArchiveKey: ak, AnswerBytes: len(rawAnswer), Observations: 5, Facts: 1,
	}); err != nil {
		t.Fatal(err)
	}
	arch, err := hs.RawArchive()
	if err != nil {
		t.Fatal(err)
	}
	if err := arch.Append("2025-06", history.RawEntry{
		Key: ak, Chat: item.Chat, Day: item.Day,
		At: "2026-12-01T00:00:00Z", Step: "daily", Text: rawAnswer,
		LineWho: map[int]string{
			1: entry.WhoSelf, 2: entry.WhoSelf, 3: entry.WhoSelf,
			4: entry.WhoSelf, 5: entry.WhoSelf, 6: entry.WhoSelf,
		},
		LineSpeaker: map[int]string{
			1: "Me", 2: "Me", 3: "Me", 4: "Me", 5: "Me", 6: "Me",
		},
	}); err != nil {
		t.Fatal(err)
	}

	proj, err := history.ReplayArchiveMonth(context.Background(), hs, "2025-06", history.ReplayOptions{AsOf: "2026-12-15"})
	if err != nil {
		t.Fatal(err)
	}
	if len(proj.ProjectionsOut) != 1 || len(proj.ProjectionsOut[0].Entries) != 6 {
		t.Fatalf("expected 6 projected entries (5 obs + 1 fact), got %d", len(proj.ProjectionsOut[0].Entries))
	}
	byText := map[string]*entry.Entry{}
	for _, e := range proj.ProjectionsOut[0].Entries {
		byText[e.Text] = e
	}

	ids = map[string]string{
		"new_obs":  byText["Replay new observation "+opsTestSecretMarker].ID,
		"merge":    byText["Replay merge observation"].ID,
		"deleted":  byText["Replay deleted observation"].ID,
		"rejected": byText["Replay rejected observation"].ID,
		"edited":   byText["Replay user edited observation"].ID,
		"new_fact": byText["Replay new fact "+opsTestSecretMarker].ID,
	}

	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.S.Entries[ids["merge"]] = &entry.Entry{
		ID: ids["merge"], Facet: entry.World, Grain: entry.Action,
		Text: "Replay merge observation", Status: entry.Stable, Origin: entry.Behavior,
		First: "2025-07-01", Last: "2026-12-01", Count: 3, Updated: "2026-12-01T00:00:00Z",
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat, Ref: "chats/synth-live", Day: "2026-12-01",
			N: 1, Who: entry.WhoSelf, Role: "user",
		}},
	}
	st.S.Entries[ids["deleted"]] = &entry.Entry{
		ID: ids["deleted"], Facet: entry.World, Grain: entry.Action,
		Text: "Replay deleted observation", Status: entry.Candidate, Deleted: true,
		First: "2025-06-01", Last: "2025-06-01",
	}
	st.S.Entries[ids["rejected"]] = &entry.Entry{
		ID: ids["rejected"], Facet: entry.World, Grain: entry.Action,
		Text: "Replay rejected observation", Status: entry.Retired,
		First: "2025-06-01", Last: "2025-06-01",
	}
	st.S.Entries[ids["edited"]] = &entry.Entry{
		ID: ids["edited"], Facet: entry.World, Grain: entry.Action,
		Text: "Replay user edited observation", Status: entry.Stable,
		User:  &entry.UserEdit{Text: "User curated wording"},
		First: "2025-06-01", Last: "2025-06-01",
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	return dir, ids
}

func TestHistoryReplayDryRunApplyAndUndoRoundTrip(t *testing.T) {
	dir, ids := buildReplayApplyFixture(t)
	statePath := filepath.Join(dir, "state.json")
	beforeBytes, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}

	// Conflicting flags must fail.
	if err := historyReplayCmd([]string{"-state", dir, "-month", "2025-06", "-dry-run=true", "-apply=true"}); err == nil {
		t.Fatal("expected error for conflicting -dry-run=true -apply=true")
	}

	// 1. Default dry-run: zero writes, exact counts, zero secret/path leakage.
	dryRep, err := runHistoryReplayWithOptions(dir, "2025-06", historyReplayOptions{
		AsOf: "2026-12-15", Apply: false,
	})
	if err != nil {
		t.Fatalf("dry-run replay: %v", err)
	}
	if !dryRep.DryRun || dryRep.Apply || dryRep.Report.ModelCalls != 0 {
		t.Fatalf("unexpected dry-run flags/model calls: %+v", dryRep)
	}
	if dryRep.Added != 2 || dryRep.Merged != 1 || dryRep.SkippedProtected != 3 || dryRep.Skipped != 3 {
		t.Fatalf("unexpected dry-run counts: added=%d merged=%d skipped=%d (protected=%d unchanged=%d)",
			dryRep.Added, dryRep.Merged, dryRep.Skipped, dryRep.SkippedProtected, dryRep.SkippedUnchanged)
	}
	dryJSON, _ := json.Marshal(dryRep)
	if strings.Contains(string(dryJSON), opsTestSecretMarker) || strings.Contains(string(dryJSON), dir) {
		t.Fatalf("history-replay JSON leaked raw text or absolute path: %s", dryJSON)
	}
	afterDryBytes, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterDryBytes) != string(beforeBytes) {
		t.Fatal("dry-run replay modified state.json")
	}

	// 2. Apply mode: writes sealed undo journal + state.json + enforces invariants.
	applyRep, err := runHistoryReplayWithOptions(dir, "2025-06", historyReplayOptions{
		AsOf: "2026-12-15", Apply: true,
	})
	if err != nil {
		t.Fatalf("apply replay: %v", err)
	}
	if applyRep.DryRun || !applyRep.Apply || applyRep.JournalID == "" || applyRep.OpID == "" {
		t.Fatalf("unexpected apply report: %+v", applyRep)
	}
	if strings.Contains(applyRep.JournalID, string(filepath.Separator)) {
		t.Fatalf("journal_id must be opaque filename only, got %q", applyRep.JournalID)
	}
	hs, _ := history.Open(dir)
	journalPath := filepath.Join(hs.UndoDir(), applyRep.JournalID)
	metaBytes, err := os.ReadFile(journalPath)
	if err != nil {
		t.Fatalf("undo journal missing: %v", err)
	}
	if strings.Contains(string(metaBytes), opsTestSecretMarker) {
		t.Fatalf("undo journal metadata leaked plaintext body: %s", metaBytes)
	}

	stAfter, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"new_obs", "new_fact"} {
		e := stAfter.S.Entries[ids[k]]
		if e == nil || e.Status != entry.Candidate || e.Count != 0 || len(e.Evidence) == 0 {
			t.Fatalf("entry %s invariant failed (must have non-empty evidence): %+v", k, e)
		}
		for _, ev := range e.Evidence {
			if ev.Era != entry.EraHistory {
				t.Fatalf("entry %s evidence era=%q, want history", k, ev.Era)
			}
		}
	}
	merged := stAfter.S.Entries[ids["merge"]]
	if merged == nil || merged.Last != "2026-12-01" || merged.First != "2025-06-15" || merged.Count != 3 || merged.Status != entry.Stable || len(merged.Evidence) != 2 {
		t.Fatalf("merged entry invariants failed: %+v", merged)
	}
	if !stAfter.S.Entries[ids["deleted"]].Deleted || stAfter.S.Entries[ids["rejected"]].Status != entry.Retired ||
		stAfter.S.Entries[ids["edited"]].User == nil || stAfter.S.Entries[ids["edited"]].User.Text != "User curated wording" {
		t.Fatal("protected entries were mutated")
	}

	// Idempotent second dry-run.
	dry2, err := runHistoryReplayWithOptions(dir, "2025-06", historyReplayOptions{
		AsOf: "2026-12-15", Apply: false,
	})
	if err != nil || dry2.Added != 0 || dry2.Merged != 0 || dry2.SkippedUnchanged != 3 || dry2.SkippedProtected != 3 {
		t.Fatalf("unexpected second dry-run: %+v err=%v", dry2, err)
	}

	// 3. One-step undo restores exact pre-replay state, deletes sealed file, and refuses double-undo.
	// Also seed a periodic citation referencing a newly added replay entry to verify replay-undo cleans it.
	peRec := curate.PeriodicEvidenceRecord{
		ID: "pe-replay-new", TargetID: ids["new_obs"], TargetKind: "entry",
		SourceTier: "periodic", Pass: "curate_weekly", Period: "2026-W49", Day: "2026-12-06",
		Provenance: []curate.PeriodicCitation{{EntryID: ids["new_obs"], Ref: "chats/synth-replay-chat", Day: "2025-06-15", Era: entry.EraHistory}},
	}
	peBytes, _ := json.Marshal(peRec)
	pePath := filepath.Join(dir, curate.PeriodicEvidenceFile)
	if err := os.WriteFile(pePath, append(peBytes, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	undoRep, err := runHistoryUndo("history-replay-undo", history.UndoOpReplay, dir, "", false)
	if err != nil {
		t.Fatalf("history-replay-undo: %v", err)
	}
	if undoRep.Deleted != 2 || undoRep.Restored != 1 || strings.Contains(undoRep.JournalID, string(filepath.Separator)) {
		t.Fatalf("unexpected undo report: %+v", undoRep)
	}
	peAfter, _ := os.ReadFile(pePath)
	if strings.Contains(string(peAfter), ids["new_obs"]) {
		t.Fatalf("replay-undo failed to clean periodic reference to deleted new entry: %s", peAfter)
	}
	afterUndoBytes, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if canonicalJSON(t, afterUndoBytes) != canonicalJSON(t, beforeBytes) {
		t.Fatalf("state.json after undo differs from pre-replay state")
	}
	// Repeating undo fails safely.
	if _, err := runHistoryUndo("history-replay-undo", history.UndoOpReplay, dir, "", false); !errors.Is(err, history.ErrUndoJournalNotFound) {
		t.Fatalf("double undo (latest) error = %v, want ErrUndoJournalNotFound", err)
	}
	if _, err := runHistoryUndo("history-replay-undo", history.UndoOpReplay, dir, applyRep.JournalID, false); !errors.Is(err, history.ErrUndoJournalConsumed) {
		t.Fatalf("double undo (explicit) error = %v, want ErrUndoJournalConsumed", err)
	}
}

func TestHistoryReplayUndoRefusesDriftAndSubsequentUserEdit(t *testing.T) {
	dir, ids := buildReplayApplyFixture(t)
	if _, err := runHistoryReplayWithOptions(dir, "2025-06", historyReplayOptions{
		AsOf: "2026-12-15", Apply: true,
	}); err != nil {
		t.Fatalf("apply replay: %v", err)
	}
	// Simulate a subsequent user edit on the merged entry.
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.S.Entries[ids["merge"]].User = &entry.UserEdit{Text: "Later user override"}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	// Undo must refuse the ENTIRE batch without deleting new_obs/new_fact or overwriting merge.
	if _, err := runHistoryUndo("history-replay-undo", history.UndoOpReplay, dir, "", false); err == nil || !strings.Contains(err.Error(), "drifted") {
		t.Fatalf("expected drift refusal on stale undo, got %v", err)
	}
	stCheck, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if stCheck.S.Entries[ids["new_obs"]] == nil || stCheck.S.Entries[ids["new_fact"]] == nil {
		t.Fatal("refused undo partially deleted entries")
	}
	if stCheck.S.Entries[ids["merge"]].User == nil || stCheck.S.Entries[ids["merge"]].User.Text != "Later user override" {
		t.Fatal("refused undo overwrote subsequent user edit")
	}
}

func TestHistoryReplayHonorsPrivacyAndForgottenSources(t *testing.T) {
	dir, ids := buildReplayApplyFixture(t)
	cfgPath := filepath.Join(t.TempDir(), "privacy-config.json")
	cfg := `{"private_keywords":["` + opsTestSecretMarker + `"],"block_senders":["blocked-person"]}`
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	// Mark source prefix forgotten in state.json too.
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.S.ForgottenSources = map[string]uint64{"synth": 1}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	// Without forgotten source, private_keywords alone skips new_obs & new_fact.
	st.S.ForgottenSources = nil
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	rep, err := runHistoryReplayWithOptions(dir, "2025-06", historyReplayOptions{
		AsOf: "2026-12-15", ConfigPath: cfgPath, Apply: true,
	})
	if err != nil {
		t.Fatalf("replay with privacy config: %v", err)
	}
	if rep.Report.ModelCalls != 0 || rep.SkippedPrivacy != 2 || rep.Added != 0 {
		t.Fatalf("expected 2 privacy-skipped entries and 0 added: %+v", rep)
	}
	stAfter, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if stAfter.S.Entries[ids["new_obs"]] != nil || stAfter.S.Entries[ids["new_fact"]] != nil {
		t.Fatal("privacy-blocked entry was written by replay")
	}
}

func TestHistoryReplayApplyRefusesLiveDeltaAndClaimsReread(t *testing.T) {
	dir, _ := buildReplayApplyFixture(t)
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.LiveDelta().Append(store.LiveDeltaEvent{
		Kind: store.LiveDeltaFastObserve, At: "2026-12-07T09:00:00Z", Day: "2026-12-07", RunID: "r1",
		Entry: &entry.Entry{ID: "e-ld", Facet: entry.Interaction, Text: "pending"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := runHistoryReplayWithOptions(dir, "2025-06", historyReplayOptions{Apply: true}); err == nil || !strings.Contains(err.Error(), "live-delta.jsonl") {
		t.Fatalf("expected live-delta refusal, got %v", err)
	}

	dir2, _ := buildReplayApplyFixture(t)
	st2, err := store.Open(dir2)
	if err != nil {
		t.Fatal(err)
	}
	st2.S.ClaimsReread = map[string][]string{"k": {"v"}}
	if err := st2.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := runHistoryReplayWithOptions(dir2, "2025-06", historyReplayOptions{Apply: true}); err == nil || !strings.Contains(err.Error(), "claims_reread") {
		t.Fatalf("expected claims_reread refusal, got %v", err)
	}
}

func TestHistoryQueueCleanCLI(t *testing.T) {
	dir := t.TempDir()
	hs, err := history.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	q := hs.TypedQueue()
	i1 := history.QueueItem{Chat: "chat-1", Day: "2025-05-01", Fingerprint: "fp1", Era: history.EraHistory, Batch: "b"}
	i2 := history.QueueItem{Chat: "chat-2", Day: "2025-06-15", Fingerprint: "fp2", Era: history.EraHistory, Batch: "b"}
	i3 := history.QueueItem{Chat: "chat-3", Day: "2025-06-20", Fingerprint: "fp3", Era: history.EraCurrent, Batch: "b"}
	for _, it := range []history.QueueItem{i1, i2, i3} {
		if _, err := q.EnqueueIfNew(it); err != nil {
			t.Fatal(err)
		}
	}
	if err := q.Ack(i3); err != nil {
		t.Fatal(err)
	}
	if err := historyQueueCleanCmd([]string{"-state", dir}); err == nil {
		t.Fatal("expected error without filter or -compact")
	}
	// Free-form caller reason must be rejected.
	if err := historyQueueCleanCmd([]string{"-state", dir, "-compact", "-reason", "free form secret text!"}); err == nil {
		t.Fatal("expected error for free-form -reason")
	}
	dry, err := runHistoryQueueClean(dir, historyQueueCleanOptions{
		Apply: false, Compact: true, Chats: []string{"chat-1"}, Reason: "operator_clean",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !dry.DryRun || dry.PendingBefore != 2 || dry.SkippedCount != 1 || dry.PendingAfter != 1 {
		t.Fatalf("unexpected dry queue clean report: %+v", dry)
	}
	if err := historyQueueCleanCmd([]string{"-state", dir, "-chat", "chat-1", "-compact", "-apply"}); err != nil {
		t.Fatalf("historyQueueCleanCmd apply: %v", err)
	}
	pending, err := q.Pending()
	if err != nil || len(pending) != 1 || pending[0].Chat != "chat-2" {
		t.Fatalf("unexpected pending after clean: %+v err=%v", pending, err)
	}
}

func TestHistoryWatermarkResetCLI(t *testing.T) {
	dir := t.TempDir()
	hs, err := history.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := hs.Watermarks().Save(map[string]history.ChatWatermark{
		"chat-a": {Messages: 10, Scanned: true},
		"chat-b": {Messages: 20, Scanned: true},
		"chat-c": {Messages: 30, Scanned: true},
	}); err != nil {
		t.Fatal(err)
	}
	if err := historyWatermarkResetCmd([]string{"-state", dir}); err == nil {
		t.Fatal("expected error without -chat or -all")
	}
	if err := historyWatermarkResetCmd([]string{"-state", dir, "-chat", "chat-a", "-all"}); err == nil {
		t.Fatal("expected error with both -chat and -all")
	}
	dry, err := runHistoryWatermarkReset(dir, historyWatermarkResetOptions{Chats: []string{"chat-a", "missing-chat"}, Apply: false})
	if err != nil || dry.ResetCount != 1 || dry.ChatsBefore != 3 || dry.ChatsAfter != 2 || len(dry.MissingChats) != 1 {
		t.Fatalf("unexpected dry watermark reset: %+v err=%v", dry, err)
	}
	if err := historyWatermarkResetCmd([]string{"-state", dir, "-chat", "chat-a,chat-b", "-apply"}); err != nil {
		t.Fatalf("apply watermark reset: %v", err)
	}
	loaded, err := hs.Watermarks().Load()
	if err != nil || len(loaded) != 1 || loaded["chat-c"].Messages != 30 {
		t.Fatalf("unexpected watermarks after partial reset: %+v err=%v", loaded, err)
	}
	if err := historyWatermarkResetCmd([]string{"-state", dir, "-all", "-apply"}); err != nil {
		t.Fatalf("apply watermark reset -all: %v", err)
	}
	loaded, err = hs.Watermarks().Load()
	if err != nil || len(loaded) != 0 {
		t.Fatalf("expected empty watermarks after -all: %+v err=%v", loaded, err)
	}
}

func TestHistoryAuditWithdrawTargetedSidecarsProtectionAndUndo(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	pureUnverified := &entry.Entry{
		ID: "h3-pure-unverified", Facet: entry.World, Grain: entry.Action,
		Text: "Pure unverified " + opsTestSecretMarker, Status: entry.Candidate, Origin: entry.Behavior, Count: 0,
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat, Ref: "chats/old-group", Day: "2025-04-01",
			N: 1, Quote: "Quote " + opsTestSecretMarker, Era: entry.EraHistory,
		}},
	}
	mixedMulti := &entry.Entry{
		ID: "h3-mixed-multi", Facet: entry.Interaction, Grain: entry.Action,
		Text: "Mixed multi " + opsTestSecretMarker, Status: entry.Stable, Origin: entry.Behavior, Count: 2,
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/old-group", Day: "2025-04-02", N: 1, Speaker: "Alice", Who: "person:alice", Era: entry.EraHistory},
			{Source: entry.SrcChat, Ref: "chats/old-group", Day: "2025-04-02", N: 2, Speaker: "Me", Who: entry.WhoSelf, Era: entry.EraHistory},
			{Source: entry.SrcChat, Ref: "chats/live-direct", Day: "2026-12-01", N: 3, Speaker: "Me", Who: entry.WhoSelf, Role: "user"},
		},
	}
	cleanSelf := &entry.Entry{
		ID: "h3-clean-self", Facet: entry.World, Grain: entry.Action,
		Text: "Clean verified self " + opsTestSecretMarker, Status: entry.Candidate, Origin: entry.Behavior, Count: 0,
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat, Ref: "chats/direct-self", Day: "2025-05-01",
			N: 1, Speaker: "Me", Who: entry.WhoSelf, Role: "user", Era: entry.EraHistory,
		}},
	}
	// P0-04: protected user-edited history entry must never be deleted or modified.
	protectedHist := &entry.Entry{
		ID: "h3-protected", Facet: entry.World, Grain: entry.Action,
		Text: "Protected " + opsTestSecretMarker, Status: entry.Stable, Origin: entry.Behavior, Count: 0,
		User: &entry.UserEdit{Text: "User edited text"},
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat, Ref: "chats/old-group", Day: "2025-04-03",
			N: 1, Era: entry.EraHistory,
		}},
	}
	// P0-04: all-history entry with Count > len(Evidence) carries truncated live sightings;
	// must NOT be physically deleted.
	truncatedDaily := &entry.Entry{
		ID: "h3-truncated-daily", Facet: entry.World, Grain: entry.Action,
		Text: "Truncated daily " + opsTestSecretMarker, Status: entry.Stable, Origin: entry.Behavior, Count: 3,
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat, Ref: "chats/old-group", Day: "2025-04-04",
			N: 1, Era: entry.EraHistory,
		}},
	}
	st.S.Entries[pureUnverified.ID] = pureUnverified
	st.S.Entries[mixedMulti.ID] = mixedMulti
	st.S.Entries[cleanSelf.ID] = cleanSelf
	st.S.Entries[protectedHist.ID] = protectedHist
	st.S.Entries[truncatedDaily.ID] = truncatedDaily
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	// Seed periodic-evidence.jsonl with BOTH withdrawn target AND an unrelated chat's EraHistory citation.
	peRecs := []curate.PeriodicEvidenceRecord{
		{
			ID: "pe-audit-drop", TargetID: pureUnverified.ID, TargetKind: "entry",
			SourceTier: "periodic", Pass: "curate_weekly", Period: "2026-W49", Day: "2026-12-06",
			Provenance: []curate.PeriodicCitation{{EntryID: pureUnverified.ID, Ref: "chats/old-group", Day: "2025-04-01", Era: entry.EraHistory}},
		},
		{
			ID: "pe-audit-keep-other-history", TargetID: cleanSelf.ID, TargetKind: "entry",
			SourceTier: "periodic", Pass: "curate_weekly", Period: "2026-W49", Day: "2026-12-06",
			Provenance: []curate.PeriodicCitation{{EntryID: cleanSelf.ID, Ref: "chats/direct-self", Day: "2025-05-01", Era: entry.EraHistory}},
		},
	}
	var peLines []string
	for _, r := range peRecs {
		b, _ := json.Marshal(r)
		peLines = append(peLines, string(b))
	}
	pePath := filepath.Join(dir, curate.PeriodicEvidenceFile)
	peBefore := strings.Join(peLines, "\n") + "\n"
	if err := os.WriteFile(pePath, []byte(peBefore), 0o600); err != nil {
		t.Fatal(err)
	}

	statePath := filepath.Join(dir, "state.json")
	beforeBytes, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Read-only audit: counts all 5 history entries, leaks zero raw text.
	auditRep, err := runHistoryAudit(dir, historyAuditOptions{})
	if err != nil {
		t.Fatalf("read-only audit: %v", err)
	}
	if auditRep.HistoryEntries != 5 || auditRep.MatchedEntries != 5 || auditRep.ByCategory["protected"] != 1 {
		t.Fatalf("unexpected audit report: %+v", auditRep)
	}
	auditJSON, _ := json.Marshal(auditRep)
	if strings.Contains(string(auditJSON), opsTestSecretMarker) || strings.Contains(string(auditJSON), dir) {
		t.Fatalf("history-audit JSON leaked raw text or path: %s", auditJSON)
	}

	// 2. Withdraw -apply: drops pureUnverified, trims mixedMulti & truncatedDaily (preserving truncatedDaily!),
	// skips protectedHist, keeps unrelated other-chat EraHistory periodic citation!
	wApply, err := runHistoryAudit(dir, historyAuditOptions{Withdraw: true, Apply: true})
	if err != nil {
		t.Fatalf("withdraw apply: %v", err)
	}
	if wApply.JournalID == "" || wApply.WithdrawnEntries != 1 || wApply.TrimmedMixedEntries != 2 || wApply.SkippedProtected != 1 {
		t.Fatalf("unexpected withdraw apply: %+v", wApply)
	}
	stAfter, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if stAfter.S.Entries[pureUnverified.ID] != nil {
		t.Fatal("pure unverified history entry was not withdrawn")
	}
	if stAfter.S.Entries[protectedHist.ID] == nil {
		t.Fatal("protected user-edited entry was deleted")
	}
	if stAfter.S.Entries[truncatedDaily.ID] == nil || stAfter.S.Entries[truncatedDaily.ID].Count != 3 {
		t.Fatalf("truncated daily-count entry was deleted or count damaged: %+v", stAfter.S.Entries[truncatedDaily.ID])
	}
	gotMixed := stAfter.S.Entries[mixedMulti.ID]
	if gotMixed == nil || len(gotMixed.Evidence) != 2 || gotMixed.Count != 2 {
		t.Fatalf("mixed entry live/self evidence or count damaged: %+v", gotMixed)
	}
	for _, ev := range gotMixed.Evidence {
		if ev.Who == "person:alice" {
			t.Fatalf("other_speaker row should have been withdrawn: %+v", gotMixed.Evidence)
		}
	}
	peAfter, _ := os.ReadFile(pePath)
	if strings.Contains(string(peAfter), "pe-audit-drop") {
		t.Fatalf("periodic sidecar still contains dropped target: %s", peAfter)
	}
	if !strings.Contains(string(peAfter), "pe-audit-keep-other-history") {
		t.Fatalf("targeted withdraw mistakenly deleted unrelated chat history citation: %s", peAfter)
	}

	// 3. One-step undo restores exact pre-withdrawal state AND periodic sidecars byte-identically!
	uRep, err := runHistoryUndo("history-audit-undo", history.UndoOpWithdraw, dir, "", false)
	if err != nil {
		t.Fatalf("history-audit-undo: %v", err)
	}
	if uRep.Restored != 3 || uRep.Deleted != 0 {
		t.Fatalf("unexpected audit undo counts: %+v", uRep)
	}
	afterUndoBytes, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if canonicalJSON(t, afterUndoBytes) != canonicalJSON(t, beforeBytes) {
		t.Fatalf("state.json after audit undo differs from pre-withdraw state")
	}
	peRestored, _ := os.ReadFile(pePath)
	if string(peRestored) != peBefore {
		t.Fatalf("periodic sidecar not restored byte-identically:\ngot =%s\nwant=%s", peRestored, peBefore)
	}
	if _, err := runHistoryUndo("history-audit-undo", history.UndoOpWithdraw, dir, wApply.JournalID, false); !errors.Is(err, history.ErrUndoJournalConsumed) {
		t.Fatalf("double audit undo error = %v, want ErrUndoJournalConsumed", err)
	}
}

func snapshotDirTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	if err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if info.IsDir() {
			out[rel+"/"] = "dir"
			return nil
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		out[rel] = history.ComputeBytesDigest(b)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestHistoryOpsDryRunZeroDiskMutation(t *testing.T) {
	dir, _ := buildReplayApplyFixture(t)
	hs, err := history.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hs.TypedQueue().EnqueueIfNew(history.QueueItem{
		Chat: "chat-q", Day: "2025-06-01", Fingerprint: "fp-q", Era: history.EraHistory, Batch: "b",
	}); err != nil {
		t.Fatal(err)
	}
	if err := hs.Watermarks().Save(map[string]history.ChatWatermark{"chat-q": {Messages: 5, Scanned: true}}); err != nil {
		t.Fatal(err)
	}

	before := snapshotDirTree(t, dir)
	if _, err := runHistoryReplayWithOptions(dir, "2025-06", historyReplayOptions{AsOf: "2026-12-15", Apply: false}); err != nil {
		t.Fatal(err)
	}
	if _, err := runHistoryAudit(dir, historyAuditOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := runHistoryQueueClean(dir, historyQueueCleanOptions{Apply: false, Compact: true, Chats: []string{"chat-q"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := runHistoryWatermarkReset(dir, historyWatermarkResetOptions{Chats: []string{"chat-q"}, Apply: false}); err != nil {
		t.Fatal(err)
	}
	after := snapshotDirTree(t, dir)
	if len(before) != len(after) {
		t.Fatalf("dry-run changed directory file count: before=%d after=%d", len(before), len(after))
	}
	for k, bv := range before {
		if after[k] != bv {
			t.Fatalf("dry-run mutated %s", k)
		}
	}
}

func TestHistoryOpsLockContentionAndCorruptLiveDelta(t *testing.T) {
	dir, _ := buildReplayApplyFixture(t)
	// P1-09: holding the exclusive serve lock must block write commands.
	lock, err := acquireServeExclusiveLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runHistoryReplayWithOptions(dir, "2025-06", historyReplayOptions{Apply: true}); err == nil || !strings.Contains(err.Error(), "running or draining") {
		t.Fatalf("expected lock contention error on replay -apply, got %v", err)
	}
	if _, err := runHistoryQueueClean(dir, historyQueueCleanOptions{Apply: true, Compact: true}); err == nil || !strings.Contains(err.Error(), "running or draining") {
		t.Fatalf("expected lock contention error on queue-clean -apply, got %v", err)
	}
	if _, err := runHistoryWatermarkReset(dir, historyWatermarkResetOptions{All: true, Apply: true}); err == nil || !strings.Contains(err.Error(), "running or draining") {
		t.Fatalf("expected lock contention error on watermark-reset -apply, got %v", err)
	}
	if _, err := runHistoryAudit(dir, historyAuditOptions{Withdraw: true, Apply: true}); err == nil || !strings.Contains(err.Error(), "running or draining") {
		t.Fatalf("expected lock contention error on audit -withdraw -apply, got %v", err)
	}
	releaseServeLock(lock)

	// P1-10: corrupt live-delta.jsonl must fail closed on write guards.
	ldPath := filepath.Join(dir, store.LiveDeltaFile)
	if err := os.WriteFile(ldPath, []byte(`{"bad_json":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runHistoryReplayWithOptions(dir, "2025-06", historyReplayOptions{Apply: true}); err == nil || !strings.Contains(err.Error(), "corrupt") {
		t.Fatalf("expected corrupt live-delta fail-closed error, got %v", err)
	}
}

func TestHistoryOpsArgValidationAndAuditPostFilterRisk(t *testing.T) {
	dir := t.TempDir()
	// P1-17: trailing positional args, empty -chat, invalid -era, and -undo with filter flags must fail.
	if err := historyWatermarkResetCmd([]string{"-state", dir, "-all", "-apply", "false"}); err == nil {
		t.Fatal("expected error on trailing positional arg")
	}
	if err := historyQueueCleanCmd([]string{"-state", dir, "-chat", "", "-compact"}); err == nil {
		t.Fatal("expected error on empty -chat")
	}
	if err := historyQueueCleanCmd([]string{"-state", dir, "-era", "bogus"}); err == nil {
		t.Fatal("expected error on invalid -era")
	}
	if err := historyAuditCmd([]string{"-state", dir, "-undo", "-chat", "chat-1"}); err == nil {
		t.Fatal("expected error combining -undo with -chat")
	}

	// P1-20: assistant and unknown are never verified_self; risk computed post-filter.
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.S.Entries["h3-mixed-chat-risk"] = &entry.Entry{
		ID: "h3-mixed-chat-risk", Facet: entry.World, Grain: entry.Action,
		Text: "Synthetic", Status: entry.Candidate, Origin: entry.Behavior,
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/chat-good", Day: "2025-05-01", N: 1, Speaker: "Me", Who: entry.WhoSelf, Role: "user", Era: entry.EraHistory},
			{Source: entry.SrcChat, Ref: "chats/chat-asst", Day: "2025-05-02", N: 2, Speaker: "Assistant", Role: "assistant", Era: entry.EraHistory},
		},
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	repGood, err := runHistoryAudit(dir, historyAuditOptions{Chats: []string{"chat-good"}})
	if err != nil {
		t.Fatal(err)
	}
	if repGood.ByCategory["verified_self"] != 1 || repGood.ByCategory["assistant"] != 0 || repGood.ByCategory["multi_speaker"] != 0 {
		t.Fatalf("post-filter risk polluted by unrelated chat: %+v", repGood.ByCategory)
	}
	repAsst, err := runHistoryAudit(dir, historyAuditOptions{Chats: []string{"chat-asst"}})
	if err != nil {
		t.Fatal(err)
	}
	if repAsst.ByCategory["assistant"] != 1 || repAsst.ByCategory["verified_self"] != 0 {
		t.Fatalf("assistant row misclassified as verified_self: %+v", repAsst.ByCategory)
	}
}

func TestHistoryReplayApplyVerifiedIdentityAndCitations(t *testing.T) {
	dir := t.TempDir()
	hs, err := history.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	raw := `{"summary":[],"observations":[{"facet":"world","type":"fact","text":"Unverified fact","kind":"state","ctx":"real","evidence":[{"n":1,"quote":"hello","speaker":"Me"}]}]}`
	arch, err := hs.RawArchive()
	if err != nil {
		t.Fatal(err)
	}
	// 1. Archive entry with NO done marker -> skipped_unverified_identity.
	if err := arch.Append("2025-06", history.RawEntry{
		Key: "ak-no-done", Chat: "chat-u", Day: "2025-06-01", Text: raw,
		LineWho: map[int]string{1: entry.WhoSelf},
	}); err != nil {
		t.Fatal(err)
	}
	// 2. Archive entry WITH done marker but NO LineWho -> skipped_unverified_citation on -apply.
	if err := hs.ExtractDone().Append(history.ExtractDoneRecord{
		Key: history.QueueKey("chat-c", "2025-06-02", "fp-c"),
		Chat: "chat-c", Day: "2025-06-02", Fingerprint: "fp-c",
		Month: "2025-06", ArchiveKey: "ak-no-linewho",
	}); err != nil {
		t.Fatal(err)
	}
	if err := arch.Append("2025-06", history.RawEntry{
		Key: "ak-no-linewho", Chat: "chat-c", Day: "2025-06-02", Text: raw,
	}); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	rep, err := runHistoryReplayWithOptions(dir, "2025-06", historyReplayOptions{Apply: true})
	if err != nil {
		t.Fatalf("replay apply: %v", err)
	}
	if rep.SkippedUnverifiedIdentity != 1 || rep.SkippedUnverifiedCitation != 1 || rep.Added != 0 {
		t.Fatalf("unexpected identity/citation skip counts: %+v", rep)
	}
}

func TestHistoryAuditPartialWithdrawClaimsAndEventReplay(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	mixed := &entry.Entry{
		ID: "h3-partial-claims", Facet: entry.Interaction, Grain: entry.Action,
		Text: "Synthetic partial withdraw entry", Status: entry.Stable, Origin: entry.Behavior, Count: 1,
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/chat-a", Day: "2025-04-01", N: 1, Who: entry.WhoSelf, Role: "user", Era: entry.EraHistory},
			{Source: entry.SrcChat, Ref: "chats/chat-b", Day: "2025-04-02", N: 1, Who: entry.WhoSelf, Role: "user", Era: entry.EraHistory},
			{Source: entry.SrcChat, Ref: "chats/chat-live", Day: "2026-12-01", N: 1, Who: entry.WhoSelf, Role: "user"},
		},
	}
	claims, err := entry.LegacyClaimsWithEvidence(mixed, mixed.Evidence, entry.ClaimBirthChannel(mixed))
	if err != nil {
		t.Fatal(err)
	}
	mixed.Claims = claims
	st.S.Entries[mixed.ID] = mixed
	if err := st.AppendEvents(entry.Event{
		V: entry.EventVersionV2, At: "2026-12-01T00:00:00Z", Kind: entry.EvCreate,
		Entry: mixed.ID, Patch: entry.MarshalPatch(&entry.EventPatch{Entry: mixed.Clone()}),
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	// Withdraw ONLY chat-a (leaves history chat-b + live chat-live intact).
	if _, err := runHistoryAudit(dir, historyAuditOptions{Withdraw: true, Apply: true, Chats: []string{"chat-a"}}); err != nil {
		t.Fatalf("partial withdraw: %v", err)
	}
	stAfter, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := stAfter.S.Entries[mixed.ID]
	if got == nil || len(got.Evidence) != 2 {
		t.Fatalf("expected 2 remaining evidence rows, got %+v", got)
	}
	if ok, why := got.Claims.ReadableFor(got.Evidence); !ok {
		t.Fatalf("claims not readable after partial withdraw: %s", why)
	}

	// P1-14: Event replay must match state.json byte-for-byte including Claims!
	evs, err := stAfter.Events()
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := curate.ReplayEntries(evs)
	if err != nil {
		t.Fatal(err)
	}
	wantC, _ := json.Marshal(got.Claims)
	gotC, _ := json.Marshal(replayed[mixed.ID].Claims)
	if string(gotC) != string(wantC) {
		t.Fatalf("replayed Claims mismatch after partial withdraw:\ngot =%s\nwant=%s", gotC, wantC)
	}
}

func canonicalJSON(t *testing.T, raw []byte) string {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("canonicalJSON unmarshal: %v", err)
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("canonicalJSON marshal: %v", err)
	}
	return string(b)
}
