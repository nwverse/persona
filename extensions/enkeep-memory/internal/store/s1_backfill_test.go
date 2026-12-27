package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestParseS1BackfillInput_Validation(t *testing.T) {
	valid := strings.Join([]string{
		`{"entry_id":"e-synth-1","evidence_index":0,"ref":"chats/persona-synth-a","day":"2026-12-01","turn":1,"qr":"q1","expected_old_class":"direct_human","verdict":"unverified","reason":"synth_pre_envelope","location":"seg-a:10","utc_ts":"2026-12-01T10:00:00Z"}`,
		`{"entry_id":"e-synth-2","evidence_index":0,"ref":"agents/host-a/synth-b","day":"2026-12-02","expected_old_class":"","verdict":"non_owner","reason":"synth_agents_ref"}`,
		`{"entry_id":"e-synth-3","evidence_index":1,"ref":"chats/persona-synth-c","day":"2026-12-15","turn":4,"expected_old_class":"direct_human","verdict":"owner","reason":"synth_verified"}`,
	}, "\n") + "\n"

	rows, sha, err := ParseS1BackfillInput([]byte(valid))
	if err != nil {
		t.Fatalf("ParseS1BackfillInput valid failed: %v", err)
	}
	if len(rows) != 3 || len(sha) != 64 {
		t.Fatalf("got rows=%d sha=%q, want 3 and 64-hex", len(rows), sha)
	}

	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"empty", "\n  \n", "zero classification rows"},
		{"duplicate_key", `{"entry_id":"e-1","evidence_index":0,"ref":"chats/persona-a","day":"2026-12-01","verdict":"owner","reason":"r1"}` + "\n" +
			`{"entry_id":"e-1","evidence_index":0,"ref":"chats/persona-a","day":"2026-12-01","verdict":"unverified","reason":"r2"}`, "duplicate key"},
		{"invalid_verdict", `{"entry_id":"e-1","evidence_index":0,"ref":"chats/persona-a","day":"2026-12-01","verdict":"maybe","reason":"r1"}`, "invalid verdict"},
		{"unknown_field", `{"entry_id":"e-1","evidence_index":0,"ref":"chats/persona-a","day":"2026-12-01","verdict":"owner","reason":"r1","extra":"bad"}`, "unknown field"},
		{"missing_reason", `{"entry_id":"e-1","evidence_index":0,"ref":"chats/persona-a","day":"2026-12-01","verdict":"owner","reason":""}`, "reason is required"},
		{"negative_index", `{"entry_id":"e-1","evidence_index":-1,"ref":"chats/persona-a","day":"2026-12-01","verdict":"owner","reason":"r1"}`, "evidence_index"},
		{"invalid_class", `{"entry_id":"e-1","evidence_index":0,"ref":"chats/persona-a","day":"2026-12-01","expected_old_class":"bogus","verdict":"owner","reason":"r1"}`, "invalid expected_old_class"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := ParseS1BackfillInput([]byte(tc.raw)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got err=%v, want substring %q", err, tc.want)
			}
		})
	}
}

func synthS1TestState() *State {
	return &State{
		Version: 1,
		Entries: map[string]*entry.Entry{
			"e-synth-1": {
				ID: "e-synth-1",
				Evidence: []entry.Evidence{
					{Source: entry.SrcAssistant, Ref: "chats/persona-synth-a", Day: "2026-12-01", N: 1, QuoteRef: "qr-1", Role: "user", Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman},
					{Source: entry.SrcAsk, Ref: "asks/2026-12-01", Day: "2026-12-01", Role: "user", Authority: entry.AuthDirectSelfCorrection},
				},
			},
			"e-synth-2": {
				ID: "e-synth-2",
				Evidence: []entry.Evidence{
					{Source: entry.SrcAssistant, Ref: "agents/host-a/synth-b", Day: "2026-12-02", N: 2, Role: "user", SessionClass: ""},
					{Source: entry.SrcAssistant, Ref: "chats/persona-synth-c", Day: "2026-12-15", N: 5, Role: "user", Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman},
				},
			},
		},
	}
}

func synthS1TestRows() []S1BackfillRow {
	return []S1BackfillRow{
		{EntryID: "e-synth-1", EvidenceIndex: 0, Ref: "chats/persona-synth-a", Day: "2026-12-01", Turn: 1, QuoteRef: "qr-1", ExpectedOldClass: entry.SessionDirectHuman, Verdict: S1VerdictUnverified, Reason: "pre_envelope_unverified", Location: "seg-a:12"},
		{EntryID: "e-synth-2", EvidenceIndex: 0, Ref: "agents/host-a/synth-b", Day: "2026-12-02", Turn: 2, ExpectedOldClass: "", Verdict: S1VerdictNonOwner, Reason: "agents_ref"},
		{EntryID: "e-synth-2", EvidenceIndex: 1, Ref: "chats/persona-synth-c", Day: "2026-12-15", Turn: 5, ExpectedOldClass: entry.SessionDirectHuman, Verdict: S1VerdictOwner, Reason: "verified_owner", Location: "seg-c:44"},
	}
}

func TestValidateS1BackfillAgainstState_WholeBatchRejection(t *testing.T) {
	st := synthS1TestState()
	rows := synthS1TestRows()

	plan, err := ValidateS1BackfillAgainstState(st, rows)
	if err != nil {
		t.Fatalf("expected clean plan, got err=%v", err)
	}
	if plan.TotalInputRows != 3 || plan.TotalLiveS1Rows != 3 || plan.RowsToChange != 2 || plan.RowsAlreadyAtTarget != 1 || plan.EntriesAffected != 2 {
		t.Fatalf("unexpected plan counts: %+v", plan)
	}
	if plan.Before.ByClass["direct_human"] != 2 || plan.Before.ByClass["unverified"] != 1 {
		t.Fatalf("unexpected before manifest: %+v", plan.Before)
	}
	if plan.After.ByClass["direct_human"] != 1 || plan.After.ByClass["unverified"] != 1 || plan.After.ByClass["dispatched_task"] != 1 {
		t.Fatalf("unexpected after manifest: %+v", plan.After)
	}

	// 1. Extra live S1 row not covered by input -> reject whole batch.
	stExtra := synthS1TestState()
	stExtra.Entries["e-synth-extra"] = &entry.Entry{
		ID:       "e-synth-extra",
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/persona-synth-x", Day: "2026-12-20", Role: "user"}},
	}
	if _, err := ValidateS1BackfillAgainstState(stExtra, rows); err == nil || !strings.Contains(err.Error(), "not present in input") {
		t.Fatalf("expected uncovered live S1 rejection, got %v", err)
	}

	// 2. Ref mismatch -> reject whole batch.
	badRef := synthS1TestRows()
	badRef[0].Ref = "chats/persona-wrong"
	if _, err := ValidateS1BackfillAgainstState(st, badRef); err == nil || !strings.Contains(err.Error(), "ref mismatch") {
		t.Fatalf("expected ref mismatch rejection, got %v", err)
	}

	// 3. Drifted session_class -> reject whole batch.
	stDrift := synthS1TestState()
	stDrift.Entries["e-synth-1"].Evidence[0].SessionClass = entry.SessionCodingAgent
	if _, err := ValidateS1BackfillAgainstState(stDrift, rows); err == nil || !strings.Contains(err.Error(), "session_class drifted") {
		t.Fatalf("expected drifted session_class rejection, got %v", err)
	}

	// 4. Non-S1 index targeted -> reject whole batch.
	badIdx := synthS1TestRows()
	badIdx[0].EvidenceIndex = 1 // S2 ask row
	if _, err := ValidateS1BackfillAgainstState(st, badIdx); err == nil || !strings.Contains(err.Error(), `source="S2"`) {
		t.Fatalf("expected non-S1 rejection, got %v", err)
	}
}

func TestS1Backfill_ApplyIdempotentAndByteExactRollback(t *testing.T) {
	dir := t.TempDir()
	stStore, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	stStore.Lock()
	for _, e := range synthS1TestState().Entries {
		stStore.PutNewEntry(e)
	}
	if err := stStore.Save(); err != nil {
		stStore.Unlock()
		t.Fatalf("initial Save: %v", err)
	}
	stStore.Unlock()
	if err := stStore.Close(); err != nil {
		t.Fatalf("initial Close: %v", err)
	}

	beforeFiles, err := TrackedStateFiles(dir)
	if err != nil || len(beforeFiles) == 0 {
		t.Fatalf("TrackedStateFiles before: files=%v err=%v", beforeFiles, err)
	}
	backupDir := filepath.Join(t.TempDir(), "backup")
	if err := BackupTrackedFiles(dir, backupDir, beforeFiles); err != nil {
		t.Fatalf("BackupTrackedFiles: %v", err)
	}

	// Apply once.
	stStore, err = Open(dir)
	if err != nil {
		t.Fatalf("Open apply: %v", err)
	}
	stStore.Lock()
	plan, err := ValidateS1BackfillAgainstState(stStore.S, synthS1TestRows())
	if err != nil {
		stStore.Unlock()
		t.Fatalf("Validate: %v", err)
	}
	updated, err := ApplyS1BackfillToStore(stStore, plan)
	if err != nil || updated != 2 {
		stStore.Unlock()
		t.Fatalf("Apply: updated=%d err=%v", updated, err)
	}
	if err := stStore.Save(); err != nil {
		stStore.Unlock()
		t.Fatalf("Save after apply: %v", err)
	}
	stStore.Unlock()
	_ = stStore.Close()

	afterFiles, err := TrackedStateFiles(dir)
	if err != nil {
		t.Fatalf("TrackedStateFiles after: %v", err)
	}
	if sameTrackedFiles(beforeFiles, afterFiles) {
		t.Fatal("expected state files to change after apply")
	}

	// Reload and confirm idempotency (0 rows to change) + exact values.
	reloaded, err := Load(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatalf("Load after apply: %v", err)
	}
	if got := reloaded.Entries["e-synth-1"].Evidence[0].SessionClass; got != "" {
		t.Fatalf("e-synth-1[0] class=%q, want empty", got)
	}
	if got := reloaded.Entries["e-synth-2"].Evidence[0].SessionClass; got != entry.SessionDispatchedTask {
		t.Fatalf("e-synth-2[0] class=%q, want dispatched_task", got)
	}
	if got := reloaded.Entries["e-synth-2"].Evidence[1].SessionClass; got != entry.SessionDirectHuman {
		t.Fatalf("e-synth-2[1] class=%q, want direct_human", got)
	}
	if got := reloaded.Entries["e-synth-1"].Evidence[1].Source; got != entry.SrcAsk {
		t.Fatalf("non-S1 evidence mutated: %q", got)
	}
	plan2, err := ValidateS1BackfillAgainstState(reloaded, synthS1TestRows())
	if err != nil || plan2.RowsToChange != 0 || plan2.RowsAlreadyAtTarget != 3 {
		t.Fatalf("idempotent re-validate failed: plan=%+v err=%v", plan2, err)
	}

	// Build signed journal and test tampered journal refusal.
	j := S1BackfillJournal{
		InputSHA256: "abc",
		BackupDir:   backupDir,
		Before:      plan.Before,
		After:       plan.After,
		BeforeFiles: beforeFiles,
		AfterFiles:  afterFiles,
		Changes:     plan.Changes,
	}
	if err := FinalizeS1BackfillJournal(&j); err != nil {
		t.Fatalf("FinalizeS1BackfillJournal: %v", err)
	}
	badJ := j
	badJ.InputSHA256 = "tampered"
	if _, err := RollbackS1BackfillFiles(dir, badJ, false); err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("expected tampered journal refusal, got %v", err)
	}

	// Byte-exact rollback restores exact beforeFiles SHA-256.
	rb, err := RollbackS1BackfillFiles(dir, j, false)
	if err != nil || !rb.Written || rb.AlreadyRolledBack {
		t.Fatalf("Rollback failed: rep=%+v err=%v", rb, err)
	}
	restoredFiles, err := TrackedStateFiles(dir)
	if err != nil {
		t.Fatalf("TrackedStateFiles restored: %v", err)
	}
	if !sameTrackedFiles(beforeFiles, restoredFiles) {
		t.Fatalf("restored files do not match beforeFiles byte-for-byte: %v", diffTrackedFiles(restoredFiles, beforeFiles))
	}

	// Re-running rollback is idempotent no-op.
	rb2, err := RollbackS1BackfillFiles(dir, j, false)
	if err != nil || !rb2.AlreadyRolledBack || rb2.Written {
		t.Fatalf("second rollback not idempotent: rep=%+v err=%v", rb2, err)
	}

	// Live drift before rollback refuses whole rollback with 0 writes.
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(`{"version":999}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := RollbackS1BackfillFiles(dir, j, false); err == nil || !strings.Contains(err.Error(), "drifted") {
		t.Fatalf("expected drift refusal on rollback, got %v", err)
	}
}
