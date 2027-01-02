package curate

import (
	"reflect"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func invalidRestoreEntry(id string) *entry.Entry {
	return &entry.Entry{ID: id, Facet: entry.World, Status: entry.Retired, Text: "Synthetic " + id,
		ValidTo: "2026-02-06", Vt: &entry.ValidTime{T: "2026-02-06"}}
}

func TestInvalidRestoreRejectsDeletedMergedAndWrong(t *testing.T) {
	cases := []struct {
		name string
		e    *entry.Entry
	}{
		{"deleted", &entry.Entry{ID: "reject-deleted", Status: entry.Stable, Deleted: true}},
		{"merged", &entry.Entry{ID: "reject-merged", Status: entry.Retired, MergedInto: "other"}},
		{"wrong", &entry.Entry{ID: "reject-wrong", Status: entry.Retired,
			Verdicts: []entry.Verdict{{Mark: ActWrong, By: "user", At: "2026-02-05T00:00:00Z"}}}},
		{"invalid-then-deleted", &entry.Entry{ID: "reject-invalid-deleted", Status: entry.Retired,
			ValidTo: "2026-02-06", Deleted: true}},
		{"valid-to-and-wrong", &entry.Entry{ID: "reject-valid-wrong", Status: entry.Retired,
			ValidTo: "2026-02-06", Vt: &entry.ValidTime{T: "2026-02-06"},
			Verdicts: []entry.Verdict{{Mark: ActWrong, By: "user", At: "2026-02-05T00:00:00Z"}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := lockedCurator(t)
			c.St.PutNewEntry(tc.e)
			c.St.S.RememberWrongLineage(store.WrongLineageForEntry(tc.e))
			before := tc.e.Clone()
			before.SetGen(tc.e.Gen())
			shields := len(c.St.S.WrongLineages)
			if err := c.RestoreInvalidEntry(tc.e.ID, "2026-02-07T12:00:00Z"); err != ErrNotInvalid {
				t.Fatalf("restore error = %v, want ErrNotInvalid", err)
			}
			if !reflect.DeepEqual(tc.e, before) || len(c.St.S.WrongLineages) != shields {
				t.Fatalf("rejected restore changed entry or shields: %+v shields=%d", tc.e, len(c.St.S.WrongLineages))
			}
		})
	}
}

func TestInvalidRestoreKeepsMemberAndSiblingWrongShields(t *testing.T) {
	c := lockedCurator(t)
	target := invalidRestoreEntry("shield-target")
	target.Members = []string{"shield-member"}
	target.LedgerRef = "rule-shared"
	member := invalidRestoreEntry("shield-member")
	member.Verdicts = []entry.Verdict{{Mark: ActWrong, By: "user", At: "2026-02-05T00:00:00Z"}}
	sibling := invalidRestoreEntry("shield-sibling")
	sibling.LedgerRef = "rule-shared"
	sibling.Verdicts = []entry.Verdict{{Mark: ActWrong, By: "user", At: "2026-02-05T00:00:00Z"}}
	for _, e := range []*entry.Entry{target, member, sibling} {
		c.St.PutNewEntry(e)
		c.St.S.RememberWrongLineage(store.WrongLineageForEntry(e))
	}
	beforeMember, beforeSibling := member.Clone(), sibling.Clone()
	beforeMember.SetGen(member.Gen())
	beforeSibling.SetGen(sibling.Gen())
	if err := c.RestoreInvalidEntry(target.ID, "2026-02-07T12:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(member, beforeMember) || !reflect.DeepEqual(sibling, beforeSibling) {
		t.Fatal("restore changed a member or sibling")
	}
	if len(c.St.S.WrongLineages) != 3 {
		t.Fatalf("wrong shields = %d, want all 3 preserved", len(c.St.S.WrongLineages))
	}
}

func TestInvalidRestoreFollowsReplacementChainAndStopsCycle(t *testing.T) {
	c := lockedCurator(t)
	a := invalidRestoreEntry("chain-a")
	a.Flags = []string{flagSupersededBy + "chain-b"}
	b := invalidRestoreEntry("chain-b")
	b.Flags = []string{flagSupersededBy + "chain-c"}
	cc := &entry.Entry{ID: "chain-c", Facet: entry.World, Status: entry.Stable, Text: "Synthetic current"}
	for _, e := range []*entry.Entry{a, b, cc} {
		c.St.PutNewEntry(e)
	}
	if err := c.RestoreInvalidEntry(a.ID, "2026-02-07T12:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if !a.Live() || b.ValidTo != "2026-02-06" || cc.Live() || cc.ValidTo != "2026-02-07" {
		t.Fatalf("chain result a=%+v b=%+v c=%+v", a, b, cc)
	}

	x := invalidRestoreEntry("cycle-x")
	x.Flags = []string{flagSupersededBy + "cycle-y"}
	y := invalidRestoreEntry("cycle-y")
	y.Flags = []string{flagSupersededBy + "cycle-x"}
	c.St.PutNewEntry(x)
	c.St.PutNewEntry(y)
	if err := c.RestoreInvalidEntry(x.ID, "2026-02-07T12:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if !x.Live() || y.ValidTo != "2026-02-06" {
		t.Fatalf("cycle restore x=%+v y=%+v", x, y)
	}
}

func TestInvalidRestoreOverlayReplayAndIdempotency(t *testing.T) {
	c := lockedCurator(t)
	target := invalidRestoreEntry("replay-target")
	target.Flags = []string{flagSupersededBy + "replay-current"}
	target.Members = []string{"replay-member"}
	target.LedgerRef = "rule-replay"
	current := &entry.Entry{ID: "replay-current", Facet: entry.World, Status: entry.Stable, Text: "Synthetic current"}
	member := invalidRestoreEntry("replay-member")
	member.LedgerRef = "rule-replay"
	for _, e := range []*entry.Entry{target, current, member} {
		c.St.PutNewEntry(e)
	}
	ev := store.LiveDeltaEvent{Kind: store.LiveDeltaInvalidRestore, TargetIDs: []string{target.ID},
		EvidenceIDs: []string{member.ID}, LedgerRef: "rule-replay", At: "2026-02-07T12:00:00Z"}
	overlay, _, _ := store.ApplyLiveDeltaOverlay(c.St.S, &store.LiveDeltaSnapshot{Events: []store.LiveDeltaEvent{ev}})
	ot, oc := overlay.Entries[target.ID], overlay.Entries[current.ID]
	if !ot.Live() || ot.ValidTo != "" || ot.Vt.T != "" || ot.Updated != ev.At {
		t.Fatalf("overlay target = %+v", ot)
	}
	if oc.Live() || oc.ValidTo != "2026-02-07" || !reflect.DeepEqual(oc.Flags, []string{flagSupersededBy + target.ID}) {
		t.Fatalf("overlay current = %+v", oc)
	}
	if err := c.applyLiveDeltaInvalidRestoreLocked(ev); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(overlay.Entries[target.ID].Flags, target.Flags) || target.ValidTo != ot.ValidTo ||
		target.Status != ot.Status || target.Vt.T != ot.Vt.T || target.Updated != ot.Updated {
		t.Fatalf("replay/overlay target mismatch: replay=%+v overlay=%+v", target, ot)
	}
	if current.ValidTo != oc.ValidTo || current.Status != oc.Status || !reflect.DeepEqual(current.Flags, oc.Flags) {
		t.Fatalf("replay/overlay replacement mismatch: replay=%+v overlay=%+v", current, oc)
	}
	if member.ValidTo != "2026-02-06" || member.Status != entry.Retired {
		t.Fatalf("member changed: %+v", member)
	}
	currentBefore := current.Clone()
	currentBefore.SetGen(current.Gen())
	if err := c.applyLiveDeltaInvalidRestoreLocked(ev); err != nil {
		t.Fatalf("second replay: %v", err)
	}
	if !reflect.DeepEqual(current, currentBefore) || target.ValidTo != "" {
		t.Fatal("second replay changed state")
	}
}

func TestInvalidRestoreWithoutEventTimeDoesNotReadWallClock(t *testing.T) {
	c := lockedCurator(t)
	e := invalidRestoreEntry("no-event-time")
	c.St.PutNewEntry(e)
	ev := store.LiveDeltaEvent{Kind: store.LiveDeltaInvalidRestore, TargetIDs: []string{e.ID}}
	overlay, _, _ := store.ApplyLiveDeltaOverlay(c.St.S, &store.LiveDeltaSnapshot{Events: []store.LiveDeltaEvent{ev}})
	if got := overlay.Entries[e.ID].Updated; got != "" {
		t.Fatalf("overlay used a fallback clock: Updated=%q", got)
	}
}

func TestDeletedWrongRightStillUsesLegacyRestore(t *testing.T) {
	c := lockedCurator(t)
	e := &entry.Entry{ID: "legacy-deleted-wrong", Facet: entry.World, Status: entry.Stable, Deleted: true,
		ValidTo: "2026-02-06", Verdicts: []entry.Verdict{{Mark: ActWrong, By: "user", At: "2026-02-05T00:00:00Z"}}}
	current := &entry.Entry{ID: "legacy-current", Facet: entry.World, Status: entry.Stable, Text: "Synthetic current"}
	c.St.PutNewEntry(e)
	c.St.PutNewEntry(current)
	err := c.applyLiveDeltaRestoreLocked(store.LiveDeltaEvent{Kind: store.LiveDeltaRestore,
		TargetIDs: []string{e.ID}, At: "2026-02-07T12:00:00Z"})
	if err != nil {
		t.Fatal(err)
	}
	if e.Deleted || e.ValidTo != "2026-02-06" || len(e.Verdicts) != 2 {
		t.Fatalf("legacy deleted+wrong restore changed invalid fields: %+v", e)
	}
	if !current.Live() {
		t.Fatalf("legacy right action retired a replacement: %+v", current)
	}
}

func TestInvalidRestoreClearsVtTAndSurvivesAnotherSettlement(t *testing.T) {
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
		t.Fatalf("closure setup status=%v entry=%+v", status, e)
	}
	c.St.Lock()
	err := c.RestoreInvalidEntry(e.ID, "2026-12-06T09:00:00Z")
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
	if rep.Totals.AppliedClosed != 0 || rep.Totals.Closed != 0 {
		t.Fatalf("restored entry closed again: %+v", rep.Totals)
	}
	e = c.St.S.Entries[e.ID]
	if !e.Live() || e.Status == entry.Retired || e.Vt.T != "" {
		t.Fatalf("restored entry did not survive settlement: %+v", e)
	}
}
