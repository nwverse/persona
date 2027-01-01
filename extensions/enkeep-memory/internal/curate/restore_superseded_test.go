package curate

import (
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestRestoreSupersededToolsEntryWinsWithoutPinning(t *testing.T) {
	c := lockedCurator(t)
	c.Now = func() time.Time { return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC) }
	c.Loc = time.UTC
	add := func(id, text, first string) *entry.Entry {
		e := &entry.Entry{
			ID: id, Facet: entry.Tools, Grain: entry.Action, Status: entry.Stable, Text: text,
			First: first, Last: first, Object: "fixture-device",
			Scopes: []entry.Scope{{Kind: entry.ScopeObject, Name: "fixture-room"}},
		}
		c.St.PutNewEntry(e)
		return e
	}
	old := add("old-restore", "Memory threshold is 8 GiB.", "2026-02-01")
	current := add("current-restore", "Memory threshold updated to 16 GiB.", "2026-02-06")
	old.ValidTo = "2026-02-06"
	old.Flags = []string{flagSupersededBy + current.ID}

	if err := c.UserAct(old.ID, ActRestore, ""); err != nil {
		t.Fatal(err)
	}
	if !old.Live() || old.Pinned || old.ValidTo != "" || SupersededByID(old) != "" {
		t.Fatalf("restored tools entry is not normally live: %+v", old)
	}
	if current.Live() || current.ValidTo == "" {
		t.Fatalf("restored user-confirmed value did not supersede the replacement: %+v", current)
	}
}

func TestInvalidateSameDayUserRightWinsAndNewerEvidenceReplaces(t *testing.T) {
	c := lockedCurator(t)
	c.Now = func() time.Time { return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC) }
	c.Loc = time.UTC
	old := &entry.Entry{ID: "old-right", Facet: entry.World, Status: entry.Stable, Text: "old synthetic",
		Verdicts: []entry.Verdict{{Mark: ActRight, By: "user", At: "2026-02-07T10:00:00Z"}}}
	newer := &entry.Entry{ID: "new-evidence", Facet: entry.World, Status: entry.Stable, Text: "new synthetic",
		Last: "2026-02-07", Evidence: []entry.Evidence{{Day: "2026-02-07"}}}
	c.St.PutNewEntry(old)
	c.St.PutNewEntry(newer)

	if err := c.Invalidate(old.ID, newer.ID, "2026-02-07", ""); err != nil {
		t.Fatal(err)
	}
	if old.ValidTo != "" {
		t.Fatalf("same-day user right must win, got ValidTo=%q", old.ValidTo)
	}
	newer.Evidence[0].Day = "2026-02-08" // Last intentionally stays behind: evidence is authoritative
	if err := c.Invalidate(old.ID, newer.ID, "2026-02-08", ""); err != nil {
		t.Fatal(err)
	}
	if old.ValidTo != "2026-02-08" || SupersededByID(old) != newer.ID {
		t.Fatalf("newer evidence did not replace the old entry: %+v", old)
	}
}

func TestLiveDeltaRestoreSupersededEntryDuringCuration(t *testing.T) {
	c := lockedCurator(t)
	old := &entry.Entry{ID: "old-live-delta", Facet: entry.World, Status: entry.Retired,
		Text: "old synthetic", ValidTo: "2026-02-06", Flags: []string{flagSupersededBy + "new-live-delta"}}
	c.St.PutNewEntry(old)
	err := c.applyLiveDeltaRestoreLocked(store.LiveDeltaEvent{
		TargetIDs: []string{old.ID}, MarkedBy: "user", At: "2026-02-07T12:00:00Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !old.Live() || old.ValidTo != "" || old.Pinned || SupersededByID(old) != "" {
		t.Fatalf("live-delta restore left the entry invalid: %+v", old)
	}
	if len(old.Verdicts) != 1 || old.Verdicts[0].Mark != ActRight || old.Verdicts[0].By != "user" {
		t.Fatalf("live-delta restore verdict = %+v", old.Verdicts)
	}

	alreadyRight := &entry.Entry{ID: "old-already-right", Facet: entry.World, Status: entry.Stable,
		Text: "old synthetic already right", ValidTo: "2026-02-06",
		Verdicts: []entry.Verdict{{Mark: ActRight, By: "user", At: "2026-02-07T12:00:00Z"}}}
	c.St.PutNewEntry(alreadyRight)
	if err := c.applyLiveDeltaRestoreLocked(store.LiveDeltaEvent{
		TargetIDs: []string{alreadyRight.ID}, MarkedBy: "user", At: "2026-02-07T12:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	if len(alreadyRight.Verdicts) != 1 {
		t.Fatalf("restore duplicated the existing right verdict: %+v", alreadyRight.Verdicts)
	}
}

func TestLiveDeltaWrongOnlyRestoreKeepsPriorRetirement(t *testing.T) {
	c := lockedCurator(t)
	e := &entry.Entry{ID: "wrong-only-retired", Facet: entry.World, Status: entry.Retired,
		Text: "old rejected hypothesis", Verdicts: []entry.Verdict{{Mark: ActWrong, By: "user", At: "2026-02-06T12:00:00Z"}}}
	c.St.PutNewEntry(e)
	if err := c.applyLiveDeltaRestoreLocked(store.LiveDeltaEvent{
		TargetIDs: []string{e.ID}, MarkedBy: "user", At: "2026-02-07T12:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	if e.Status != entry.Retired || e.Live() {
		t.Fatalf("wrong-only restore must not promote a previously retired entry: %+v", e)
	}
}

func TestRestoreDeletedOnlyDoesNotAddRightVerdict(t *testing.T) {
	c := lockedCurator(t)
	e := &entry.Entry{ID: "deleted-only", Facet: entry.World, Status: entry.Stable, Deleted: true,
		Verdicts: []entry.Verdict{{Mark: ActWrong, By: "assistant", At: "2026-02-01T00:00:00Z"}}}
	c.St.PutNewEntry(e)
	before := len(e.Verdicts)
	if err := c.UserAct(e.ID, ActRestore, ""); err != nil {
		t.Fatal(err)
	}
	if e.Deleted || len(e.Verdicts) != before {
		t.Fatalf("deleted-only restore changed more than Deleted: %+v", e)
	}
}
