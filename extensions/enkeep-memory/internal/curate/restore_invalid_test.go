package curate

import (
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestRestoreRetiredWithoutValidTo(t *testing.T) {
	c := lockedCurator(t)
	e := &entry.Entry{ID: "retired-no-date", Facet: entry.World, Status: entry.Retired,
		Text: "Synthetic retired memory", First: "2026-02-01", Last: "2026-02-01"}
	c.St.PutNewEntry(e)

	if err := c.UserAct(e.ID, ActRestore, ""); err != nil {
		t.Fatal(err)
	}
	if !e.Live() || e.Status != entry.Stable || e.Pinned {
		t.Fatalf("retired entry without a date was not restored normally: %+v", e)
	}
	if len(e.Verdicts) != 1 || e.Verdicts[0].Mark != ActRight || e.Verdicts[0].By != "user" {
		t.Fatalf("restore verdict = %+v", e.Verdicts)
	}
}

func TestRestoreClearsVtTAndSurvivesAnotherSettlement(t *testing.T) {
	c, _ := newCurator(t, nil, "review")
	c.Cfg.SettleV2 = SettleV2On
	e := wp14LevelEntry("restore-vt-entry", "synth-level-m", entry.Stable, "",
		wp14Evidence(entry.SrcChat, "chats/restore-vt", "2026-12-04", 1, entry.WhoSelf, "user", nil))
	c.St.PutNewEntry(e)

	c.St.Lock()
	status := c.applySettleClosure(settle.ClosedInterval{ID: e.ID, ValidTo: "2026-12-05"}, "restore-test", "")
	c.St.Unlock()
	e = c.St.S.Entries[e.ID]
	if status != settleClosureApplied || e.Vt == nil || e.Vt.T != "2026-12-05" {
		t.Fatalf("closure setup status=%s entry=%+v", status, e)
	}

	c.Now = func() time.Time { return time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC) }
	c.St.Lock()
	err := c.UserAct(e.ID, ActRestore, "")
	c.St.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	e = c.St.S.Entries[e.ID]
	if !e.Live() || e.ValidTo != "" || e.Vt == nil || e.Vt.T != "" {
		t.Fatalf("restore left an ended interval: %+v", e)
	}

	rep, err := c.RunSettleV2("2026-12-06", wp14Run())
	if err != nil {
		t.Fatal(err)
	}
	e = c.St.S.Entries[e.ID]
	if rep.Totals.AppliedClosed != 0 || rep.Totals.Closed != 0 {
		t.Fatalf("restored entry was closed again by stale validity: %+v", rep.Totals)
	}
	if !e.Live() || e.Status == entry.Retired || e.Vt == nil || e.Vt.T != "" {
		t.Fatalf("restored entry did not survive settlement: %+v", e)
	}
}

func TestRestoreDuringCurationTouchesOnlyTargetInOverlayAndReplay(t *testing.T) {
	newCase := func(t *testing.T) (*Curator, *entry.Entry, *entry.Entry, *entry.Entry, *entry.Entry, store.LiveDeltaEvent) {
		t.Helper()
		c, _ := newCurator(t, nil, "review")
		target := &entry.Entry{ID: "restore-target", Facet: entry.World, Status: entry.Retired,
			Text: "Synthetic target", ValidTo: "2026-02-06", Vt: &entry.ValidTime{T: "2026-02-06"},
			Flags: []string{flagSupersededBy + "restore-current"}, Members: []string{"restore-member"}, LedgerRef: "rule-shared"}
		current := &entry.Entry{ID: "restore-current", Facet: entry.World, Status: entry.Stable,
			Text: "Synthetic current", LedgerRef: "rule-shared"}
		member := &entry.Entry{ID: "restore-member", Facet: entry.World, Status: entry.Retired,
			Text: "Synthetic member", ValidTo: "2026-02-06", Vt: &entry.ValidTime{T: "2026-02-06"},
			LedgerRef: "rule-shared", Verdicts: []entry.Verdict{{Mark: ActWrong, By: "user", At: "2026-02-05T00:00:00Z"}}}
		sibling := &entry.Entry{ID: "restore-sibling", Facet: entry.World, Status: entry.Retired, Deleted: true,
			Text: "Synthetic sibling", ValidTo: "2026-02-06", LedgerRef: "rule-shared"}
		for _, e := range []*entry.Entry{target, current, member, sibling} {
			c.St.PutNewEntry(e)
		}
		c.St.S.RememberWrongLineage(store.WrongLineageForEntry(target))
		ev := store.LiveDeltaEvent{Kind: store.LiveDeltaRestore, TargetIDs: []string{target.ID},
			EvidenceIDs: []string{member.ID}, LedgerRef: "rule-shared", MarkedBy: "user", At: "2026-02-07T12:00:00Z"}
		return c, target, current, member, sibling, ev
	}

	t.Run("overlay", func(t *testing.T) {
		c, target, current, member, sibling, ev := newCase(t)
		snap := &store.LiveDeltaSnapshot{Events: []store.LiveDeltaEvent{ev}}
		overlay, _, _ := store.ApplyLiveDeltaOverlay(c.St.S, snap)
		gotTarget := overlay.Entries[target.ID]
		if !gotTarget.Live() || gotTarget.Vt == nil || gotTarget.Vt.T != "" {
			t.Fatalf("overlay did not restore target immediately: %+v", gotTarget)
		}
		if got := overlay.Entries[current.ID]; got.Live() || got.ValidTo == "" {
			t.Fatalf("overlay did not retire the current replacement: %+v", got)
		}
		if gotMember := overlay.Entries[member.ID]; gotMember.ValidTo != "2026-02-06" || gotMember.Status != entry.Retired || len(gotMember.Verdicts) != 1 {
			t.Fatalf("overlay restored a member too: %+v", gotMember)
		}
		if got := overlay.Entries[sibling.ID]; !got.Deleted || got.ValidTo != "2026-02-06" {
			t.Fatalf("overlay restored a same-ledger sibling too: %+v", got)
		}
		if len(overlay.WrongLineages) != 0 {
			t.Fatalf("target correction shield was not cleared: %+v", overlay.WrongLineages)
		}
	})

	t.Run("replay", func(t *testing.T) {
		c, target, current, member, sibling, ev := newCase(t)
		c.St.Lock()
		err := c.applyLiveDeltaRestoreLocked(ev)
		c.St.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		if !target.Live() || target.Vt == nil || target.Vt.T != "" {
			t.Fatalf("replay did not restore target: %+v", target)
		}
		if current.Live() || current.ValidTo == "" {
			t.Fatalf("replay did not retire current replacement: %+v", current)
		}
		if member.ValidTo != "2026-02-06" || member.Status != entry.Retired || len(member.Verdicts) != 1 {
			t.Fatalf("replay restored a member too: %+v", member)
		}
		if !sibling.Deleted || sibling.ValidTo != "2026-02-06" {
			t.Fatalf("replay restored a same-ledger sibling too: %+v", sibling)
		}
		if len(c.St.S.WrongLineages) != 0 {
			t.Fatalf("replay did not clear target correction shield: %+v", c.St.S.WrongLineages)
		}
	})
}

func TestRestoreSupersededToolsEntryWinsWithoutPinning(t *testing.T) {
	c := lockedCurator(t)
	c.Now = func() time.Time { return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC) }
	add := func(id, text string) *entry.Entry {
		e := &entry.Entry{ID: id, Facet: entry.Tools, Grain: entry.Action, Status: entry.Stable, Text: text,
			First: "2026-02-01", Last: "2026-02-01", Object: "fixture-device",
			Scopes: []entry.Scope{{Kind: entry.ScopeObject, Name: "fixture-room"}}}
		c.St.PutNewEntry(e)
		return e
	}
	old := add("old-tools-restore", "Synthetic threshold is 8 GiB.")
	current := add("current-tools-restore", "Synthetic threshold is 16 GiB.")
	old.ValidTo = "2026-02-06"
	old.Flags = []string{flagSupersededBy + current.ID}

	if err := c.UserAct(old.ID, ActRestore, ""); err != nil {
		t.Fatal(err)
	}
	if !old.Live() || old.Pinned || old.ValidTo != "" || entry.SupersededByID(old) != "" {
		t.Fatalf("restored tools entry is not normally live: %+v", old)
	}
	if current.Live() || current.ValidTo == "" || current.Vt == nil || current.Vt.T == "" {
		t.Fatalf("restored old entry did not retire its replacement: %+v", current)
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

func TestRestoreWrongOnlyKeepsPriorRetirement(t *testing.T) {
	c := lockedCurator(t)
	e := &entry.Entry{ID: "wrong-only-retired", Facet: entry.World, Status: entry.Retired,
		Text: "Synthetic rejected hypothesis", Verdicts: []entry.Verdict{{Mark: ActWrong, By: "user", At: "2026-02-06T12:00:00Z"}}}
	c.St.PutNewEntry(e)
	if err := c.UserAct(e.ID, ActRestore, ""); err != nil {
		t.Fatal(err)
	}
	if e.Status != entry.Retired || e.Live() {
		t.Fatalf("wrong-only restore must not promote a previously retired entry: %+v", e)
	}
}
