package curate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func aiAct(f entry.Facet, text, ref, day, quote string) *entry.Entry {
	return &entry.Entry{
		Facet: f, Grain: entry.Action, Text: text, Domain: entry.Work,
		Scopes:   []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: ref, Day: day, N: 1, Role: "assistant", Quote: quote}},
	}
}

func toolAct(f entry.Facet, text, ref, day, quote string) *entry.Entry {
	return &entry.Entry{
		Facet: f, Grain: entry.Action, Text: text, Domain: entry.Work,
		Scopes:   []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{Source: entry.SrcTools, Ref: ref, Day: day, N: 1, Role: "assistant", Quote: quote}},
	}
}

func TestSupersedeLaterWinsBothOrders(t *testing.T) {
	t.Run("old_then_new", func(t *testing.T) {
		c := lockedCurator(t)
		oldID := c.Observe(act(entry.World, "project-x uses green build", "chats/c1", "2026-12-20", "quote-old"), "t")
		newID := c.Observe(act(entry.World, "project-x uses blue build", "chats/c2", "2026-12-25", "quote-new"), "t")
		if err := c.supersede(oldID, newID, "2026-12-25", "t"); err != nil {
			t.Fatal(err)
		}
		older, newer := c.St.S.Entries[oldID], c.St.S.Entries[newID]
		if !newer.Live() || newer.ValidTo != "" {
			t.Fatalf("later entry should stay live: %+v", newer)
		}
		if older.Live() || older.Deleted || older.ValidFrom != "2026-12-20" || older.ValidTo != "2026-12-25" ||
			!slices.Contains(older.Flags, flagSupersededBy+newID) {
			t.Fatalf("earlier entry should be preserved and marked superseded: %+v", older)
		}
	})

	t.Run("new_then_old", func(t *testing.T) {
		c := lockedCurator(t)
		newID := c.Observe(act(entry.World, "project-x uses blue build", "chats/c2", "2026-12-25", "quote-new"), "t")
		oldID := c.Observe(act(entry.World, "project-x uses green build", "chats/c1", "2026-12-20", "quote-old"), "t")
		if err := c.supersede(newID, oldID, "2026-12-20", "t"); err != nil {
			t.Fatal(err)
		}
		older, newer := c.St.S.Entries[oldID], c.St.S.Entries[newID]
		if !newer.Live() || newer.ValidTo != "" {
			t.Fatalf("later entry should stay live when older arrives second: %+v", newer)
		}
		if older.Live() || older.Deleted || older.ValidFrom != "2026-12-20" || older.ValidTo != "2026-12-25" ||
			!slices.Contains(older.Flags, flagSupersededBy+newID) {
			t.Fatalf("earlier entry should be preserved and marked superseded by later: %+v", older)
		}
	})

	t.Run("class_member_date_wins_even_without_parent_last", func(t *testing.T) {
		c := lockedCurator(t)
		cls := c.create(&entry.Entry{Facet: entry.Judgement, Grain: entry.Class, Text: "class-later",
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}}, "t")
		mID := c.Observe(act(entry.Judgement, "member-later", "chats/c2", "2026-12-26", "quote-m"), "t")
		if err := c.File(mID, cls.ID, "t"); err != nil {
			t.Fatal(err)
		}
		cls.First, cls.Last = "", ""
		olderID := c.Observe(act(entry.Judgement, "action-earlier", "chats/c1", "2026-12-22", "quote-old"), "t")
		if err := c.supersede(cls.ID, olderID, "2026-12-22", "t"); err != nil {
			t.Fatal(err)
		}
		if !c.St.S.Entries[cls.ID].Live() {
			t.Fatalf("class with later member should stay live: %+v", c.St.S.Entries[cls.ID])
		}
		older := c.St.S.Entries[olderID]
		if older.Live() || older.Deleted || older.ValidFrom != "2026-12-22" || older.ValidTo != "2026-12-26" ||
			!slices.Contains(older.Flags, flagSupersededBy+cls.ID) {
			t.Fatalf("earlier action should be superseded by class: %+v", older)
		}
	})
}

func TestSupersedeDispatchedOwnerDateUsesUnifiedResolution(t *testing.T) {
	for _, tc := range []struct {
		name          string
		session       entry.SessionClass
		wantOwnerWins bool
	}{
		{name: "ordinary dispatched row counts", session: entry.SessionDispatchedTask, wantOwnerWins: true},
		{name: "scheduled row never counts", session: entry.SessionScheduled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := lockedCurator(t)
			a := aiAct(entry.World, "later AI repetition", "chats/ai", "2026-12-30", "assistant repeated old mode")
			b := act(entry.World, "owner changed mode", "agents/host-a/ses-owner", "2026-12-24", "verify the source and change mode")
			b.Evidence[0].Who = entry.WhoSelf
			b.Evidence[0].Authority = entry.AuthDirectSelfCorrection
			b.Evidence[0].SessionClass = entry.SessionDirectHuman
			a.ID, b.ID = "e-ai", "e-owner"
			c.St.S.Entries["e-ai"] = a
			c.St.S.Entries["e-owner"] = b
			c.St.S.SeenSessions = map[string]*store.SeenSession{
				"host-a/ses-owner": {SessionClass: tc.session},
			}
			if err := c.supersede("e-ai", "e-owner", "2026-12-24", "t"); err != nil {
				t.Fatal(err)
			}
			a, b = c.St.S.Entries["e-ai"], c.St.S.Entries["e-owner"]
			if tc.wantOwnerWins {
				if !b.Live() || a.Live() {
					t.Fatalf("owner date should keep B live: a=%+v b=%+v", a, b)
				}
			} else if !a.Live() || b.Live() {
				t.Fatalf("scheduled row must not change all-evidence winner: a=%+v b=%+v", a, b)
			}
		})
	}
}

func TestSupersedeOldOwnerDateWinsAgainstNewerCallOrder(t *testing.T) {
	c := lockedCurator(t)
	oldOwner := act(entry.World, "owner later correction", "agents/host-a/ses-owner", "2026-12-24", "verify the source first")
	newOwner := act(entry.World, "owner earlier correction", "agents/host-a/ses-owner", "2026-12-20", "change the mode")
	newOwner.Evidence = append(newOwner.Evidence, entry.Evidence{
		Source: entry.SrcAssistant, Ref: "chats/ai", Day: "2026-12-31", Role: "assistant", Quote: "later AI repetition",
	})
	for _, e := range []*entry.Entry{oldOwner, newOwner} {
		e.Evidence[0].Who = entry.WhoSelf
		e.Evidence[0].Authority = entry.AuthDirectSelfCorrection
		e.Evidence[0].SessionClass = entry.SessionDirectHuman
	}
	oldOwner.ID, newOwner.ID = "e-old-owner", "e-new-owner"
	c.St.S.Entries[oldOwner.ID] = oldOwner
	c.St.S.Entries[newOwner.ID] = newOwner
	c.St.S.SeenSessions = map[string]*store.SeenSession{
		"host-a/ses-owner": {SessionClass: entry.SessionDispatchedTask},
	}
	if err := c.supersede(oldOwner.ID, newOwner.ID, "2026-12-24", "t"); err != nil {
		t.Fatal(err)
	}
	oldOwner, newOwner = c.St.S.Entries[oldOwner.ID], c.St.S.Entries[newOwner.ID]
	if !oldOwner.Live() || newOwner.Live() || !slices.Contains(newOwner.Flags, flagSupersededBy+oldOwner.ID) {
		t.Fatalf("later old-side owner date must win: old=%+v new=%+v", oldOwner, newOwner)
	}
}

func TestInvalidateRemainsPureExecution(t *testing.T) {
	c := lockedCurator(t)
	laterID := c.Observe(act(entry.World, "project-x later statement", "chats/c2", "2026-12-25", "quote-later"), "t")
	earlierID := c.Observe(act(entry.World, "project-x earlier statement", "chats/c1", "2026-12-20", "quote-earlier"), "t")
	if err := c.Invalidate(laterID, earlierID, "2026-12-20", "t"); err != nil {
		t.Fatal(err)
	}
	later, earlier := c.St.S.Entries[laterID], c.St.S.Entries[earlierID]
	if later.Live() || later.ValidTo != "2026-12-20" || !slices.Contains(later.Flags, flagSupersededBy+earlierID) {
		t.Fatalf("Invalidate must execute directly without date comparison: %+v", later)
	}
	if !earlier.Live() || earlier.ValidFrom != "2026-12-20" {
		t.Fatalf("Invalidate winner should stay live: %+v", earlier)
	}
}

func TestSupersedeOwnerQuoteBeatsLaterAIQuote(t *testing.T) {
	t.Run("ai_then_owner", func(t *testing.T) {
		c := lockedCurator(t)
		aID := c.Observe(aiAct(entry.World, "project-x uses mode-a", "chats/ai", "2026-12-30", "assistant repeated mode-a"), "t")
		bID := c.Observe(act(entry.World, "project-x switched to mode-b", "chats/user", "2026-12-24", "switch to mode-b"), "t")
		if err := c.supersede(aID, bID, "2026-12-24", "t"); err != nil {
			t.Fatal(err)
		}
		a, b := c.St.S.Entries[aID], c.St.S.Entries[bID]
		if !b.Live() || b.ValidTo != "" || b.ValidFrom != "2026-12-24" {
			t.Fatalf("owner quote B must stay live without pushing ValidFrom later: %+v", b)
		}
		if a.Live() || a.Deleted || a.ValidTo != "2026-12-30" || !slices.Contains(a.Flags, flagSupersededBy+bID) {
			t.Fatalf("AI-only A must be superseded with ValidTo >= its last day: %+v", a)
		}
	})

	t.Run("consolidate_ai_then_owner", func(t *testing.T) {
		c := lockedCurator(t)
		ctx := context.Background()
		aEntry := aiAct(entry.Tools, "project-x uses mode-a", "chats/ai", "2026-12-30", "assistant repeated mode-a")
		bEntry := act(entry.Tools, "project-x switched to mode-b", "chats/user", "2026-12-24", "switch to mode-b")
		c.Observe(aEntry, "r1")
		mFirst := &funcModel{answer: func(step string, in map[string]any) any {
			its, _ := items(in)
			return map[string]any{"decisions": []any{map[string]any{
				"item": its[0]["id"], "action": "new", "reason": "start",
				"new": map[string]any{"key": "k1", "type": "mode", "text": aEntry.Text},
			}}}
		}}
		if err := c.Consolidate(ctx, mFirst, "2026-12-31", newRunT()); err != nil {
			t.Fatal(err)
		}
		c.Observe(bEntry, "r2")
		mReplace := &funcModel{answer: func(step string, in map[string]any) any {
			its, _ := items(in)
			cands := its[0]["candidates"].([]any)
			if len(cands) == 0 {
				t.Fatalf("expected existing tools class candidate for %q", bEntry.Text)
			}
			return map[string]any{"decisions": []any{map[string]any{
				"item": its[0]["id"], "action": "replaces", "entry": cands[0], "reason": "changed mode",
			}}}
		}}
		if err := c.Consolidate(ctx, mReplace, "2026-12-31", newRunT()); err != nil {
			t.Fatal(err)
		}
		var liveClasses, superseded []*entry.Entry
		for _, e := range c.St.S.Entries {
			if e.Facet != entry.Tools {
				continue
			}
			if e.Grain == entry.Class && e.Live() {
				liveClasses = append(liveClasses, e)
			}
			if slices.ContainsFunc(e.Flags, func(f string) bool { return strings.HasPrefix(f, flagSupersededBy) }) {
				superseded = append(superseded, e)
			}
		}
		if len(liveClasses) != 1 || liveClasses[0].Text != bEntry.Text ||
			(liveClasses[0].ValidFrom != "" && liveClasses[0].ValidFrom != "2026-12-24") {
			t.Fatalf("want owner B live class without pushed ValidFrom, got %+v", liveClasses)
		}
		if len(superseded) != 1 || superseded[0].Deleted || superseded[0].Live() ||
			superseded[0].Text != aEntry.Text || superseded[0].ValidTo != "2026-12-30" {
			t.Fatalf("want AI-only A superseded on 2026-12-30, got %+v", superseded)
		}
	})
}

func TestSupersedeBothOwnerQuotesIgnoreLaterAIEvidence(t *testing.T) {
	setup := func(t *testing.T) (*Curator, string, string) {
		t.Helper()
		c := lockedCurator(t)
		// Entry A has an earlier owner quote (12-20) plus a later AI quote (12-30).
		clsA := c.create(&entry.Entry{Facet: entry.World, Grain: entry.Class, Text: "project-x uses mode-a",
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}}, "t")
		mOwner := c.Observe(act(entry.World, "project-x mode-a owner", "chats/u1", "2026-12-20", "use mode-a"), "t")
		mAI := c.Observe(aiAct(entry.World, "project-x mode-a ai repeat", "chats/ai1", "2026-12-30", "assistant repeated mode-a"), "t")
		if err := c.File(mOwner, clsA.ID, "t"); err != nil {
			t.Fatal(err)
		}
		if err := c.File(mAI, clsA.ID, "t"); err != nil {
			t.Fatal(err)
		}
		// Entry B has a later owner quote (12-24) with no later AI evidence.
		bID := c.Observe(act(entry.World, "project-x uses mode-b", "chats/u2", "2026-12-24", "switch to mode-b"), "t")
		return c, clsA.ID, bID
	}

	assertBKept := func(t *testing.T, c *Curator, aID, bID string) {
		t.Helper()
		a, b := c.St.S.Entries[aID], c.St.S.Entries[bID]
		if !b.Live() || b.ValidTo != "" || b.ValidFrom != "2026-12-24" {
			t.Fatalf("later owner-quote B must stay live without pushing ValidFrom: %+v", b)
		}
		if a.Live() || a.Deleted || a.ValidTo != "2026-12-30" || !slices.Contains(a.Flags, flagSupersededBy+bID) {
			t.Fatalf("earlier owner-quote A (with later AI) must be superseded by B with ValidTo >= 12-30: %+v", a)
		}
	}

	t.Run("earlier_owner_existing_then_later_owner_incoming", func(t *testing.T) {
		c, aID, bID := setup(t)
		if err := c.supersede(aID, bID, "2026-12-24", "t"); err != nil {
			t.Fatal(err)
		}
		assertBKept(t, c, aID, bID)
	})

	t.Run("later_owner_existing_then_earlier_owner_incoming", func(t *testing.T) {
		c, aID, bID := setup(t)
		if err := c.supersede(bID, aID, "2026-12-30", "t"); err != nil {
			t.Fatal(err)
		}
		assertBKept(t, c, aID, bID)
	})
}

func TestSupersedeNonLiveExistingNeverReverses(t *testing.T) {
	cases := []struct {
		name string
		kill func(e *entry.Entry)
	}{
		{name: "deleted", kill: func(e *entry.Entry) { e.Deleted = true }},
		{name: "marked_wrong", kill: func(e *entry.Entry) { e.Verdicts = []entry.Verdict{{Mark: "wrong", At: "2026-12-30", By: "user"}} }},
		{name: "invalidated", kill: func(e *entry.Entry) { e.ValidTo = "2026-12-30" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := lockedCurator(t)
			oldID := c.Observe(act(entry.World, "project-x dead-later-"+tc.name, "chats/c2", "2026-12-30", "quote-dead"), "t")
			newID := c.Observe(act(entry.World, "project-x live-earlier-"+tc.name, "chats/c1", "2026-12-20", "quote-live"), "t")
			tc.kill(c.St.S.Entries[oldID])
			if c.St.S.Entries[oldID].Live() {
				t.Fatalf("fixture old entry must not be live")
			}
			if err := c.supersede(oldID, newID, "2026-12-20", "t"); err != nil {
				t.Fatal(err)
			}
			newer := c.St.S.Entries[newID]
			if !newer.Live() || newer.ValidTo != "" || newer.ValidFrom != "2026-12-20" ||
				slices.ContainsFunc(newer.Flags, func(f string) bool { return strings.HasPrefix(f, flagSupersededBy) }) {
				t.Fatalf("incoming live entry must stay live and not be superseded by non-live old: %+v", newer)
			}
		})
	}
}

func TestSupersedeIncomingWithoutOwnerQuoteComparesAllEvidence(t *testing.T) {
	// Intentional asymmetry: when incoming has no owner quote (e.g. daily tool/AI update),
	// supersede compares all-evidence dates so newer operational evidence can replace an older
	// owner statement; backfill of older evidence is still blocked by the reverse branch.
	t.Run("old_owner_1210_vs_new_tool_1224_keeps_new_intentional", func(t *testing.T) {
		c := lockedCurator(t)
		oldID := c.Observe(act(entry.World, "task-x is in progress", "chats/u1", "2026-12-10", "working on task-x"), "t")
		newID := c.Observe(toolAct(entry.World, "task-x is completed", "tools/t1", "2026-12-24", "task-x marked done"), "t")
		if err := c.supersede(oldID, newID, "2026-12-24", "t"); err != nil {
			t.Fatal(err)
		}
		oldE, newE := c.St.S.Entries[oldID], c.St.S.Entries[newID]
		if !newE.Live() || newE.ValidTo != "" || newE.ValidFrom != "2026-12-24" {
			t.Fatalf("later tool-only entry must stay live: %+v", newE)
		}
		if oldE.Live() || oldE.Deleted || oldE.ValidTo != "2026-12-24" || !slices.Contains(oldE.Flags, flagSupersededBy+newID) {
			t.Fatalf("earlier owner entry should be superseded by later tool evidence: %+v", oldE)
		}
	})

	t.Run("old_all_1230_vs_new_tool_1224_keeps_old", func(t *testing.T) {
		c := lockedCurator(t)
		cls := c.create(&entry.Entry{Facet: entry.Tools, Grain: entry.Class, Text: "task-x still open",
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}}, "t")
		m1 := c.Observe(act(entry.Tools, "task-x started Dec 10", "chats/u1", "2026-12-10", "started task-x"), "t")
		m2 := c.Observe(toolAct(entry.Tools, "task-x checked Dec 30", "tools/t2", "2026-12-30", "still open on Dec 30"), "t")
		if err := c.File(m1, cls.ID, "t"); err != nil {
			t.Fatal(err)
		}
		if err := c.File(m2, cls.ID, "t"); err != nil {
			t.Fatal(err)
		}
		newID := c.Observe(toolAct(entry.Tools, "task-x done Dec 24", "tools/t1", "2026-12-24", "done on Dec 24"), "t")
		if err := c.supersede(cls.ID, newID, "2026-12-24", "t"); err != nil {
			t.Fatal(err)
		}
		oldE, newE := c.St.S.Entries[cls.ID], c.St.S.Entries[newID]
		if !oldE.Live() || oldE.ValidTo != "" || oldE.ValidFrom != "2026-12-10" {
			t.Fatalf("existing entry with later all-evidence (12-30) must stay live without pushing ValidFrom: %+v", oldE)
		}
		if newE.Live() || newE.Deleted || newE.ValidTo < "2026-12-24" || !slices.Contains(newE.Flags, flagSupersededBy+cls.ID) {
			t.Fatalf("earlier tool-only incoming entry must be superseded by 12-30 existing: %+v", newE)
		}
	})

	t.Run("consolidate_owner_1210_then_tool_1224_keeps_new", func(t *testing.T) {
		c := lockedCurator(t)
		ctx := context.Background()
		oldEntry := act(entry.Tools, "task-x is in progress", "chats/u1", "2026-12-10", "working on task-x")
		newEntry := toolAct(entry.Tools, "task-x is completed", "tools/t1", "2026-12-24", "task-x marked done")
		c.Observe(oldEntry, "r1")
		mFirst := &funcModel{answer: func(step string, in map[string]any) any {
			its, _ := items(in)
			return map[string]any{"decisions": []any{map[string]any{
				"item": its[0]["id"], "action": "new", "reason": "start",
				"new": map[string]any{"key": "k1", "type": "status", "text": oldEntry.Text},
			}}}
		}}
		if err := c.Consolidate(ctx, mFirst, "2026-12-31", newRunT()); err != nil {
			t.Fatal(err)
		}
		c.Observe(newEntry, "r2")
		mReplace := &funcModel{answer: func(step string, in map[string]any) any {
			its, _ := items(in)
			cands := its[0]["candidates"].([]any)
			if len(cands) == 0 {
				t.Fatalf("expected existing tools class candidate")
			}
			return map[string]any{"decisions": []any{map[string]any{
				"item": its[0]["id"], "action": "replaces", "entry": cands[0], "reason": "completed",
			}}}
		}}
		if err := c.Consolidate(ctx, mReplace, "2026-12-31", newRunT()); err != nil {
			t.Fatal(err)
		}
		var liveClasses, superseded []*entry.Entry
		for _, e := range c.St.S.Entries {
			if e.Facet != entry.Tools {
				continue
			}
			if e.Grain == entry.Class && e.Live() {
				liveClasses = append(liveClasses, e)
			}
			if slices.ContainsFunc(e.Flags, func(f string) bool { return strings.HasPrefix(f, flagSupersededBy) }) {
				superseded = append(superseded, e)
			}
		}
		if len(liveClasses) != 1 || liveClasses[0].Text != newEntry.Text {
			t.Fatalf("want later tool entry live class, got %+v", liveClasses)
		}
		if len(superseded) != 1 || superseded[0].Deleted || superseded[0].Live() || superseded[0].Text != oldEntry.Text {
			t.Fatalf("want earlier owner class superseded, got %+v", superseded)
		}
	})
}

func TestSupersedeWithoutOwnerQuotesComparesAllEvidenceBothOrders(t *testing.T) {
	t.Run("old_then_new", func(t *testing.T) {
		c := lockedCurator(t)
		oldID := c.Observe(aiAct(entry.World, "project-x ai note old", "chats/ai1", "2026-12-20", "ai-old"), "t")
		newID := c.Observe(aiAct(entry.World, "project-x ai note new", "chats/ai2", "2026-12-25", "ai-new"), "t")
		if err := c.supersede(oldID, newID, "2026-12-25", "t"); err != nil {
			t.Fatal(err)
		}
		older, newer := c.St.S.Entries[oldID], c.St.S.Entries[newID]
		if !newer.Live() || older.Live() || older.ValidTo != "2026-12-25" || !slices.Contains(older.Flags, flagSupersededBy+newID) {
			t.Fatalf("later non-owner entry should win: old=%+v new=%+v", older, newer)
		}
	})

	t.Run("new_then_old", func(t *testing.T) {
		c := lockedCurator(t)
		newID := c.Observe(aiAct(entry.World, "project-x ai note new", "chats/ai2", "2026-12-25", "ai-new"), "t")
		oldID := c.Observe(aiAct(entry.World, "project-x ai note old", "chats/ai1", "2026-12-20", "ai-old"), "t")
		if err := c.supersede(newID, oldID, "2026-12-20", "t"); err != nil {
			t.Fatal(err)
		}
		older, newer := c.St.S.Entries[oldID], c.St.S.Entries[newID]
		if !newer.Live() || older.Live() || older.ValidTo != "2026-12-25" || !slices.Contains(older.Flags, flagSupersededBy+newID) {
			t.Fatalf("later non-owner entry should win in reverse order: old=%+v new=%+v", older, newer)
		}
	})

	t.Run("same_day_keeps_incoming", func(t *testing.T) {
		c := lockedCurator(t)
		firstID := c.Observe(aiAct(entry.World, "project-x ai draft", "chats/ai1", "2026-12-25", "ai-1"), "t")
		secondID := c.Observe(aiAct(entry.World, "project-x ai final", "chats/ai2", "2026-12-25", "ai-2"), "t")
		if err := c.supersede(firstID, secondID, "2026-12-25", "t"); err != nil {
			t.Fatal(err)
		}
		first, second := c.St.S.Entries[firstID], c.St.S.Entries[secondID]
		if !second.Live() || first.Live() || !slices.Contains(first.Flags, flagSupersededBy+secondID) {
			t.Fatalf("same-day non-owner incoming should win: first=%+v second=%+v", first, second)
		}
	})
}

func TestSupersedeReversePreservesWinnerValidFrom(t *testing.T) {
	c := lockedCurator(t)
	cls := c.create(&entry.Entry{Facet: entry.Judgement, Grain: entry.Class, Text: "rule active since Dec 10",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}}, "t")
	m1 := c.Observe(act(entry.Judgement, "rule observed Dec 10", "chats/c1", "2026-12-10", "q-dec10"), "t")
	m2 := c.Observe(act(entry.Judgement, "rule observed Dec 30", "chats/c3", "2026-12-30", "q-dec30"), "t")
	if err := c.File(m1, cls.ID, "t"); err != nil {
		t.Fatal(err)
	}
	if err := c.File(m2, cls.ID, "t"); err != nil {
		t.Fatal(err)
	}
	if got := c.St.S.Entries[cls.ID]; got.First != "2026-12-10" || got.Last != "2026-12-30" || got.ValidFrom != "" {
		t.Fatalf("unexpected fixture class dates: %+v", got)
	}
	earlierID := c.Observe(act(entry.Judgement, "old rule from Dec 20", "chats/c2", "2026-12-20", "q-dec20"), "t")
	if err := c.supersede(cls.ID, earlierID, "2026-12-20", "t"); err != nil {
		t.Fatal(err)
	}
	winner := c.St.S.Entries[cls.ID]
	loser := c.St.S.Entries[earlierID]
	if !winner.Live() || winner.ValidFrom != "2026-12-10" {
		t.Fatalf("reverse supersede must keep winner ValidFrom at First (2026-12-10), got %+v", winner)
	}
	if loser.Live() || loser.Deleted || loser.ValidTo != "2026-12-30" || !slices.Contains(loser.Flags, flagSupersededBy+cls.ID) {
		t.Fatalf("earlier loser must be preserved with ValidTo >= its last day: %+v", loser)
	}
}

func TestSupersedeSameDayKeepsIncoming(t *testing.T) {
	c := lockedCurator(t)
	firstID := c.Observe(act(entry.World, "project-x uses draft plan", "chats/c1", "2026-12-22", "quote-1"), "t")
	secondID := c.Observe(act(entry.World, "project-x uses final plan", "chats/c2", "2026-12-22", "quote-2"), "t")
	if err := c.supersede(firstID, secondID, "2026-12-22", "t"); err != nil {
		t.Fatal(err)
	}
	first, second := c.St.S.Entries[firstID], c.St.S.Entries[secondID]
	if !second.Live() || second.ValidTo != "" {
		t.Fatalf("same-day incoming should stay live: %+v", second)
	}
	if first.Live() || first.Deleted || first.ValidTo != "2026-12-22" ||
		!slices.Contains(first.Flags, flagSupersededBy+secondID) {
		t.Fatalf("same-day existing should be superseded by incoming: %+v", first)
	}
}

func TestSupersedeMissingOrInvalidQuoteDateSkips(t *testing.T) {
	cases := []struct {
		name     string
		oldDay   string
		newerDay string
	}{
		{name: "old_empty", oldDay: "", newerDay: "2026-12-25"},
		{name: "newer_empty", oldDay: "2026-12-20", newerDay: ""},
		{name: "old_malformed", oldDay: "not-a-date", newerDay: "2026-12-25"},
		{name: "newer_invalid_calendar", oldDay: "2026-12-20", newerDay: "2026-13-45"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := lockedCurator(t)
			var logs []string
			c.Logf = func(format string, args ...any) {
				logs = append(logs, fmt.Sprintf(format, args...))
			}
			oldE := c.create(&entry.Entry{Facet: entry.World, Grain: entry.Action, Text: "old-" + tc.name, First: tc.oldDay, Last: tc.oldDay}, "t")
			newE := c.create(&entry.Entry{Facet: entry.World, Grain: entry.Action, Text: "new-" + tc.name, First: tc.newerDay, Last: tc.newerDay}, "t")
			err := c.supersede(oldE.ID, newE.ID, "2026-12-25", "t")
			if !errors.Is(err, errMissingQuoteDate) {
				t.Fatalf("got err=%v, want errMissingQuoteDate", err)
			}
			for _, e := range []*entry.Entry{c.St.S.Entries[oldE.ID], c.St.S.Entries[newE.ID]} {
				if !e.Live() || e.ValidTo != "" || slices.ContainsFunc(e.Flags, func(f string) bool {
					return strings.HasPrefix(f, flagSupersededBy)
				}) {
					t.Fatalf("entry must remain untouched when quote date is unreadable: %+v", e)
				}
			}
			if !slices.ContainsFunc(logs, func(s string) bool { return strings.Contains(s, "missing quote date") }) {
				t.Fatalf("expected missing quote date reason in logs, got %v", logs)
			}
		})
	}
}

func TestSupersedeProtectedEntriesUntouched(t *testing.T) {
	t.Run("pinned_old_vs_newer", func(t *testing.T) {
		c := lockedCurator(t)
		oldID := c.Observe(act(entry.World, "pinned-old", "chats/c1", "2026-12-20", "q1"), "t")
		newID := c.Observe(act(entry.World, "unpinned-new", "chats/c2", "2026-12-25", "q2"), "t")
		c.St.S.Entries[oldID].Pinned = true
		if err := c.supersede(oldID, newID, "2026-12-25", "t"); err == nil {
			t.Fatal("expected error when target is pinned")
		}
		if !c.St.S.Entries[oldID].Live() || !c.St.S.Entries[newID].Live() {
			t.Fatalf("both entries should remain live: old=%+v new=%+v", c.St.S.Entries[oldID], c.St.S.Entries[newID])
		}
	})

	t.Run("user_edited_old_vs_newer", func(t *testing.T) {
		c := lockedCurator(t)
		oldID := c.Observe(act(entry.World, "edited-old", "chats/c1", "2026-12-20", "q1"), "t")
		newID := c.Observe(act(entry.World, "unpinned-new", "chats/c2", "2026-12-25", "q2"), "t")
		c.St.S.Entries[oldID].User = &entry.UserEdit{Text: "user-edited text", At: "2026-12-21"}
		if err := c.supersede(oldID, newID, "2026-12-25", "t"); err == nil {
			t.Fatal("expected error when target is user-edited")
		}
		if !c.St.S.Entries[oldID].Live() || !c.St.S.Entries[newID].Live() {
			t.Fatalf("both entries should remain live: old=%+v new=%+v", c.St.S.Entries[oldID], c.St.S.Entries[newID])
		}
	})

	t.Run("pinned_earlier_incoming_vs_newer_existing", func(t *testing.T) {
		c := lockedCurator(t)
		existingID := c.Observe(act(entry.World, "later-existing", "chats/c2", "2026-12-25", "q2"), "t")
		c.St.S.Entries[existingID].First = "2026-12-10"
		incomingID := c.Observe(act(entry.World, "pinned-earlier", "chats/c1", "2026-12-20", "q1"), "t")
		c.St.S.Entries[incomingID].Pinned = true
		if err := c.supersede(existingID, incomingID, "2026-12-20", "t"); err == nil {
			t.Fatal("expected error when swapped loser is pinned")
		}
		if !c.St.S.Entries[existingID].Live() || !c.St.S.Entries[incomingID].Live() || c.St.S.Entries[existingID].ValidFrom != "" {
			t.Fatalf("both entries should remain untouched: existing=%+v incoming=%+v", c.St.S.Entries[existingID], c.St.S.Entries[incomingID])
		}
	})

	t.Run("pinned_newer_existing_vs_unpinned_earlier_incoming", func(t *testing.T) {
		c := lockedCurator(t)
		existingID := c.Observe(act(entry.World, "pinned-later", "chats/c2", "2026-12-25", "q2"), "t")
		incomingID := c.Observe(act(entry.World, "unpinned-earlier", "chats/c1", "2026-12-20", "q1"), "t")
		c.St.S.Entries[existingID].Pinned = true
		if err := c.supersede(existingID, incomingID, "2026-12-20", "t"); err != nil {
			t.Fatalf("unpinned earlier incoming should be invalidated by pinned later existing: %v", err)
		}
		if !c.St.S.Entries[existingID].Live() {
			t.Fatalf("pinned later existing must stay live: %+v", c.St.S.Entries[existingID])
		}
		inc := c.St.S.Entries[incomingID]
		if inc.Live() || inc.Deleted || !slices.Contains(inc.Flags, flagSupersededBy+existingID) {
			t.Fatalf("earlier incoming should be invalidated by pinned later existing: %+v", inc)
		}
	})
}

func TestConsolidateReplacesOrderIndependent(t *testing.T) {
	runClassOrder := func(t *testing.T, newFirst bool) (liveText string) {
		t.Helper()
		c := lockedCurator(t)
		ctx := context.Background()
		earlier := act(entry.Judgement, "project-x prefers green builds", "chats/old", "2026-12-20", "quote-green")
		later := act(entry.Judgement, "project-x prefers blue builds", "chats/new", "2026-12-25", "quote-blue")
		first, second := earlier, later
		if newFirst {
			first, second = later, earlier
		}
		c.Observe(first, "r1")
		mNew := &funcModel{answer: func(step string, in map[string]any) any {
			its, _ := items(in)
			return map[string]any{"decisions": []any{map[string]any{
				"item": its[0]["id"], "action": "new", "reason": "start",
				"new": map[string]any{"key": "k1", "type": "build", "text": first.Text},
			}}}
		}}
		if err := c.Consolidate(ctx, mNew, "2026-12-28", newRunT()); err != nil {
			t.Fatal(err)
		}
		c.Observe(second, "r2")
		mReplace := &funcModel{answer: func(step string, in map[string]any) any {
			its, _ := items(in)
			cands := its[0]["candidates"].([]any)
			if len(cands) == 0 {
				t.Fatalf("expected existing class candidate for %q", second.Text)
			}
			return map[string]any{"decisions": []any{map[string]any{
				"item": its[0]["id"], "action": "replaces", "entry": cands[0], "reason": "changed choice",
			}}}
		}}
		if err := c.Consolidate(ctx, mReplace, "2026-12-28", newRunT()); err != nil {
			t.Fatal(err)
		}
		var liveClasses []*entry.Entry
		var superseded []*entry.Entry
		for _, e := range c.St.S.Entries {
			if e.Facet != entry.Judgement {
				continue
			}
			if e.Grain == entry.Class && e.Live() {
				liveClasses = append(liveClasses, e)
			}
			if slices.ContainsFunc(e.Flags, func(f string) bool { return strings.HasPrefix(f, flagSupersededBy) }) {
				superseded = append(superseded, e)
			}
		}
		if len(liveClasses) != 1 {
			t.Fatalf("want 1 live class, got %d: %+v", len(liveClasses), liveClasses)
		}
		if len(superseded) != 1 || superseded[0].Deleted || superseded[0].Live() || superseded[0].Text != earlier.Text {
			t.Fatalf("want earlier entry preserved and marked superseded, got %+v", superseded)
		}
		if len(pending(c.St.S, "2026-12-28")[entry.Judgement]) != 0 {
			t.Fatalf("unexpected pending actions left: %+v", pending(c.St.S, "2026-12-28")[entry.Judgement])
		}
		return liveClasses[0].Text
	}

	gotOldThenNew := runClassOrder(t, false)
	gotNewThenOld := runClassOrder(t, true)
	const want = "project-x prefers blue builds"
	if gotOldThenNew != want || gotNewThenOld != want {
		t.Fatalf("order mismatch: old_then_new=%q new_then_old=%q want=%q", gotOldThenNew, gotNewThenOld, want)
	}
}

func TestConsolidateReplacesMissingDateAndProtected(t *testing.T) {
	t.Run("missing_date", func(t *testing.T) {
		c := lockedCurator(t)
		target := c.create(&entry.Entry{Facet: entry.Judgement, Grain: entry.Class, Text: "project-x undated rule",
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}}, "t")
		incomingID := c.Observe(act(entry.Judgement, "project-x dated rule", "chats/c2", "2026-12-25", "quote-new"), "t")
		m := &funcModel{answer: func(step string, in map[string]any) any {
			its, _ := items(in)
			cands := its[0]["candidates"].([]any)
			if len(cands) == 0 {
				t.Fatal("expected undated class candidate")
			}
			return map[string]any{"decisions": []any{map[string]any{
				"item": its[0]["id"], "action": "replaces", "entry": cands[0], "reason": "replace",
			}}}
		}}
		run := newRunT()
		if err := c.Consolidate(context.Background(), m, "2026-12-28", run); err != nil {
			t.Fatal(err)
		}
		if !c.St.S.Entries[target.ID].Live() || !c.St.S.Entries[incomingID].Live() {
			t.Fatalf("both entries must stay live on missing date: target=%+v incoming=%+v",
				c.St.S.Entries[target.ID], c.St.S.Entries[incomingID])
		}
		if run.Counts["consolidate_missing_date"] != 1 || run.Counts["consolidate_protected"] != 0 {
			t.Fatalf("unexpected counts: %v", run.Counts)
		}
		evs, err := c.St.Events()
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(evs, func(ev entry.Event) bool { return strings.Contains(ev.Detail, "missing_date") }) {
			t.Fatalf("expected missing_date reason in event log")
		}
	})

	t.Run("pinned_target", func(t *testing.T) {
		c := lockedCurator(t)
		target := c.create(&entry.Entry{Facet: entry.Judgement, Grain: entry.Class, Text: "project-x pinned rule",
			First: "2026-12-20", Last: "2026-12-20", Pinned: true, Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}}, "t")
		c.Observe(act(entry.Judgement, "project-x newer rule", "chats/c2", "2026-12-25", "quote-new"), "t")
		m := &funcModel{answer: func(step string, in map[string]any) any {
			its, _ := items(in)
			cands := its[0]["candidates"].([]any)
			if len(cands) == 0 {
				t.Fatal("expected pinned class candidate")
			}
			return map[string]any{"decisions": []any{map[string]any{
				"item": its[0]["id"], "action": "replaces", "entry": cands[0], "reason": "replace",
			}}}
		}}
		run := newRunT()
		if err := c.Consolidate(context.Background(), m, "2026-12-28", run); err != nil {
			t.Fatal(err)
		}
		if !c.St.S.Entries[target.ID].Live() || run.Counts["consolidate_protected"] != 1 {
			t.Fatalf("pinned target must stay live: entry=%+v counts=%v", c.St.S.Entries[target.ID], run.Counts)
		}
	})
}

func TestCardEndsRespectsLaterQuoteDate(t *testing.T) {
	t.Run("chronological", func(t *testing.T) {
		c := cardCurator(t)
		oldAct := cardAct(c, pA, entry.PartFact, "role", "role-old", "chats/g1", "2026-11-02", pA, false)
		existing := c.create(&entry.Entry{Facet: entry.People, Grain: entry.Class, Person: pA, Part: entry.PartFact,
			Type: "role", Text: "leads team-alpha", Flags: []string{people.FlagCard, flagNoAutoMerge}}, "t")
		if err := c.File(oldAct, existing.ID, "t"); err != nil {
			t.Fatal(err)
		}
		cardAct(c, pA, entry.PartFact, "role", "role-new", "chats/g2", "2026-11-05", pA, false)
		m := cardsAnswer(func(in map[string]any) any {
			it, ls := cardIDs(in)
			return map[string]any{"lines": []any{
				map[string]any{"line": "", "part": "fact", "dim": "role", "text": "leads team-beta",
					"items": []string{it["role-new"]}, "ends": ls["leads team-alpha"]},
			}, "skip": []string{}, "advice": ""}
		})
		run := newRunT()
		c.RunCards(context.Background(), m, "2026-11-08", run)
		facts := peopleClasses(c.St.S, pA, entry.PartFact)
		if len(facts) != 1 || facts[0].Text != "leads team-beta" {
			t.Fatalf("want newer fact live, got %+v", facts)
		}
		oldLine := c.St.S.Entries[existing.ID]
		if oldLine.Live() || oldLine.ValidTo != "2026-11-08" || !slices.Contains(oldLine.Flags, flagSupersededBy+facts[0].ID) {
			t.Fatalf("older fact line should be ended on today: %+v", oldLine)
		}
		if run.Counts["cards_facts_ended"] != 1 {
			t.Fatalf("counts=%v", run.Counts)
		}
	})

	t.Run("reverse_order", func(t *testing.T) {
		c := cardCurator(t)
		newAct := cardAct(c, pA, entry.PartFact, "role", "role-new", "chats/g2", "2026-11-05", pA, false)
		existing := c.create(&entry.Entry{Facet: entry.People, Grain: entry.Class, Person: pA, Part: entry.PartFact,
			Type: "role", Text: "leads team-beta", Flags: []string{people.FlagCard, flagNoAutoMerge}}, "t")
		if err := c.File(newAct, existing.ID, "t"); err != nil {
			t.Fatal(err)
		}
		cardAct(c, pA, entry.PartFact, "role", "role-old", "chats/g1", "2026-11-02", pA, false)
		m := cardsAnswer(func(in map[string]any) any {
			it, ls := cardIDs(in)
			return map[string]any{"lines": []any{
				map[string]any{"line": "", "part": "fact", "dim": "role", "text": "leads team-alpha",
					"items": []string{it["role-old"]}, "ends": ls["leads team-beta"]},
			}, "skip": []string{}, "advice": ""}
		})
		run := newRunT()
		c.RunCards(context.Background(), m, "2026-11-08", run)
		facts := peopleClasses(c.St.S, pA, entry.PartFact)
		if len(facts) != 1 || facts[0].ID != existing.ID {
			t.Fatalf("want later existing fact to stay live, got %+v", facts)
		}
		oldLineID := EntryID(entry.People, entry.Class, "leads team-alpha", pA)
		oldLine := c.St.S.Entries[oldLineID]
		if oldLine == nil || oldLine.Live() || oldLine.Deleted || oldLine.ValidTo != "2026-11-05" ||
			!slices.Contains(oldLine.Flags, flagSupersededBy+existing.ID) {
			t.Fatalf("earlier incoming card line should be superseded by later existing: %+v", oldLine)
		}
		if run.Counts["cards_facts_ended"] != 0 {
			t.Fatalf("reverse supersede must not increment cards_facts_ended: counts=%v", run.Counts)
		}
	})

	t.Run("reverse_order_overall_skips_invalidated_line_and_situation", func(t *testing.T) {
		c := cardCurator(t)
		newAct := cardAct(c, pA, entry.PartFact, "role", "role-new", "chats/g2", "2026-11-05", pA, false)
		lineRole := c.create(&entry.Entry{Facet: entry.People, Grain: entry.Class, Person: pA, Part: entry.PartFact,
			Type: "role", Text: "leads team-beta", Flags: []string{people.FlagCard, flagNoAutoMerge}}, "t")
		if err := c.File(newAct, lineRole.ID, "t"); err != nil {
			t.Fatal(err)
		}
		projAct := cardAct(c, pA, entry.PartFact, "project", "proj-1", "chats/g3", "2026-11-03", pA, false)
		lineProj := c.create(&entry.Entry{Facet: entry.People, Grain: entry.Class, Person: pA, Part: entry.PartFact,
			Type: "project", Text: "owns project-x", Flags: []string{people.FlagCard, flagNoAutoMerge}}, "t")
		if err := c.File(projAct, lineProj.ID, "t"); err != nil {
			t.Fatal(err)
		}
		styleAct := cardAct(c, pA, entry.PartFact, "style", "style-1", "chats/g4", "2026-11-04", pA, false)
		lineStyle := c.create(&entry.Entry{Facet: entry.People, Grain: entry.Class, Person: pA, Part: entry.PartFact,
			Type: "style", Text: "prefers async review", Flags: []string{people.FlagCard, flagNoAutoMerge}}, "t")
		if err := c.File(styleAct, lineStyle.ID, "t"); err != nil {
			t.Fatal(err)
		}
		cardAct(c, pA, entry.PartFact, "role", "role-old", "chats/g1", "2026-11-02", pA, false)
		m := cardsAnswer(func(in map[string]any) any {
			it, ls := cardIDs(in)
			return map[string]any{
				"lines": []any{
					map[string]any{"line": "", "key": "k-old", "part": "fact", "dim": "role", "text": "leads team-alpha",
						"items": []string{it["role-old"]}, "ends": ls["leads team-beta"]},
				},
				"skip":   []string{},
				"advice": "",
				"overall": map[string]any{
					"text":    "collaborates directly via async reviews",
					"default": "schedules formal sync meetings",
					"lines":   []string{ls["leads team-beta"], ls["owns project-x"], ls["prefers async review"], "k-old"},
					"situations": []any{
						map[string]any{"name": "project_work", "lines": []string{ls["leads team-beta"], ls["owns project-x"]}},
						map[string]any{"name": "code_review", "lines": []string{ls["prefers async review"]}},
						map[string]any{"name": "legacy_role", "lines": []string{"k-old"}},
					},
				},
			}
		})
		run := newRunT()
		c.RunCards(context.Background(), m, "2026-11-08", run)
		if run.Counts["cards_facts_ended"] != 0 {
			t.Fatalf("reverse supersede must not increment cards_facts_ended: counts=%v", run.Counts)
		}
		deadLineID := EntryID(entry.People, entry.Class, "leads team-alpha", pA)
		if dead := c.St.S.Entries[deadLineID]; dead == nil || dead.Live() {
			t.Fatalf("expected reverse-superseded line to be non-live: %+v", dead)
		}
		var overall *entry.Entry
		for _, e := range c.St.S.Entries {
			if e.Facet == entry.People && e.Grain == entry.Abstract && e.Person == pA && e.Type == "overall" && e.Live() {
				overall = e
			}
		}
		if overall == nil {
			t.Fatalf("expected overall entry to be created from live lines, counts=%v", run.Counts)
		}
		if slices.Contains(overall.Members, deadLineID) {
			t.Fatalf("overall.Members must not contain invalidated line %s: %+v", deadLineID, overall.Members)
		}
		if slices.Contains(overall.Situations, "legacy_role") {
			t.Fatalf("overall.Situations must not contain situation backed only by invalidated line: %+v", overall.Situations)
		}
		if !slices.Contains(overall.Situations, "project_work") || !slices.Contains(overall.Situations, "code_review") {
			t.Fatalf("expected live situations kept in overall.Situations: %+v", overall.Situations)
		}
	})

	t.Run("reverse_order_overall_blocked_when_second_situation_only_has_invalidated_line", func(t *testing.T) {
		c := cardCurator(t)
		newAct := cardAct(c, pA, entry.PartFact, "role", "role-new", "chats/g2", "2026-11-05", pA, false)
		lineRole := c.create(&entry.Entry{Facet: entry.People, Grain: entry.Class, Person: pA, Part: entry.PartFact,
			Type: "role", Text: "leads team-beta", Flags: []string{people.FlagCard, flagNoAutoMerge}}, "t")
		if err := c.File(newAct, lineRole.ID, "t"); err != nil {
			t.Fatal(err)
		}
		projAct := cardAct(c, pA, entry.PartFact, "project", "proj-1", "chats/g3", "2026-11-03", pA, false)
		lineProj := c.create(&entry.Entry{Facet: entry.People, Grain: entry.Class, Person: pA, Part: entry.PartFact,
			Type: "project", Text: "owns project-x", Flags: []string{people.FlagCard, flagNoAutoMerge}}, "t")
		if err := c.File(projAct, lineProj.ID, "t"); err != nil {
			t.Fatal(err)
		}
		styleAct := cardAct(c, pA, entry.PartFact, "style", "style-1", "chats/g4", "2026-11-04", pA, false)
		lineStyle := c.create(&entry.Entry{Facet: entry.People, Grain: entry.Class, Person: pA, Part: entry.PartFact,
			Type: "style", Text: "prefers async review", Flags: []string{people.FlagCard, flagNoAutoMerge}}, "t")
		if err := c.File(styleAct, lineStyle.ID, "t"); err != nil {
			t.Fatal(err)
		}
		cardAct(c, pA, entry.PartFact, "role", "role-old", "chats/g1", "2026-11-02", pA, false)
		m := cardsAnswer(func(in map[string]any) any {
			it, ls := cardIDs(in)
			return map[string]any{
				"lines": []any{
					map[string]any{"line": "", "key": "k-old", "part": "fact", "dim": "role", "text": "leads team-alpha",
						"items": []string{it["role-old"]}, "ends": ls["leads team-beta"]},
				},
				"skip":   []string{},
				"advice": "",
				"overall": map[string]any{
					"text":    "collaborates directly via async reviews",
					"default": "schedules formal sync meetings",
					"lines":   []string{ls["leads team-beta"], ls["owns project-x"], ls["prefers async review"], "k-old"},
					"situations": []any{
						map[string]any{"name": "project_work", "lines": []string{ls["leads team-beta"], ls["owns project-x"], ls["prefers async review"]}},
						map[string]any{"name": "legacy_role", "lines": []string{"k-old"}},
					},
				},
			}
		})
		run := newRunT()
		c.RunCards(context.Background(), m, "2026-11-08", run)
		if run.Counts["cards_overall_blocked_situations"] != 1 || run.Counts["cards_overall_new"] != 0 {
			t.Fatalf("expected overall blocked on situations when second situation only cites invalidated line: counts=%v", run.Counts)
		}
	})
}

func TestSupersedeIncompleteSidecarEvidenceSkips(t *testing.T) {
	dir := t.TempDir()
	st1, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st1.Lock()
	st1.S.Entries["w-old-sidecar"] = &entry.Entry{
		ID: "w-old-sidecar", Facet: entry.World, Grain: entry.Action,
		Text: "project-x uses green build", Domain: entry.Work, Status: entry.Stable,
		First: "2026-12-10", Last: "2026-12-28",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{
			// Externalized row: later owner quote (2026-12-28).
			{Source: entry.SrcChat, Ref: "chats/user-late", Day: "2026-12-28", N: 1, Role: "user", Quote: "keep green build"},
			// Last row kept inline as representative: earlier AI quote (2026-12-10), not an owner quote.
			{Source: entry.SrcAssistant, Ref: "chats/ai-early", Day: "2026-12-10", N: 1, Role: "assistant", Quote: "assistant noted green"},
		},
	}
	st1.S.Entries["w-new-sidecar"] = &entry.Entry{
		ID: "w-new-sidecar", Facet: entry.World, Grain: entry.Action,
		Text: "project-x uses blue build", Domain: entry.Work, Status: entry.Candidate,
		First: "2026-12-24", Last: "2026-12-24",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/user-mid", Day: "2026-12-24", N: 1, Role: "user", Quote: "switch to blue"},
		},
	}
	if err := st1.Save(); err != nil {
		st1.Unlock()
		t.Fatal(err)
	}
	if _, err := st1.MigrateToSplit(store.SplitMigrateOptions{}); err != nil {
		st1.Unlock()
		t.Fatal(err)
	}
	st1.Unlock()
	_ = st1.Close()

	st2, err := store.OpenWithOptions(dir, store.OpenOptions{LazyEvidence: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	st2.Lock()
	defer st2.Unlock()

	oldE, newE := st2.S.Entries["w-old-sidecar"], st2.S.Entries["w-new-sidecar"]
	if oldE == nil || newE == nil || len(oldE.Evidence) != 1 || st2.S.EntryEvidenceCount(oldE) != 2 {
		t.Fatalf("expected lazy old entry with 1 inline row and count=2: old=%+v count=%d", oldE, st2.S.EntryEvidenceCount(oldE))
	}

	evFiles, err := filepath.Glob(filepath.Join(dir, store.EvidenceDirName, "hot-evidence-gen-*.jsonl"))
	if err != nil || len(evFiles) == 0 {
		t.Fatalf("expected hot-evidence sidecar files under %s: %v", dir, err)
	}
	for _, f := range evFiles {
		if err := os.Rename(f, f+".hidden"); err != nil {
			t.Fatal(err)
		}
		f := f
		defer func() { _ = os.Rename(f+".hidden", f) }()
	}
	if _, err := st2.S.EntryEvidenceStrict(oldE); err == nil {
		t.Fatalf("expected EntryEvidenceStrict error after hiding sidecar")
	}

	var logged []string
	c := &Curator{St: st2, Logf: func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }}
	err = c.supersede(oldE.ID, newE.ID, "2026-12-24", "t")
	if !errors.Is(err, errMissingQuoteDate) {
		t.Fatalf("want errMissingQuoteDate when sidecar evidence is unreadable, got %v", err)
	}
	if len(logged) == 0 {
		t.Fatalf("expected supersede skip log on incomplete evidence")
	}
	if !oldE.Live() || oldE.ValidTo != "" || oldE.ValidFrom != "" || len(oldE.Flags) != 0 {
		t.Fatalf("old entry must remain untouched when evidence is unreadable: %+v", oldE)
	}
	if !newE.Live() || newE.ValidTo != "" || newE.ValidFrom != "" || len(newE.Flags) != 0 {
		t.Fatalf("new entry must remain untouched when evidence is unreadable: %+v", newE)
	}
}
