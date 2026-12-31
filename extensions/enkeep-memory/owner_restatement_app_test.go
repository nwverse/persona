package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func rootOwnerEvidence(day string, n int, quote string) entry.Evidence {
	return entry.Evidence{
		Source: entry.SrcAssistant, Ref: "chats/persona-main", Day: day, N: n,
		Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Quote: quote,
	}
}

func rootObserveOwner(t *testing.T, a *app, text, day string, n int, quote string) string {
	t.Helper()
	return rootObserveOwnerRows(t, a, text, day, map[int]string{n: quote})
}

func rootObserveOwnerRows(t *testing.T, a *app, text, day string, rows map[int]string) string {
	t.Helper()
	return rootObserveOwnerRowsWithDomain(t, a, text, day, "", rows)
}

func rootObserveOwnerWorkRows(t *testing.T, a *app, text, day string, rows map[int]string) string {
	t.Helper()
	return rootObserveOwnerRowsWithDomain(t, a, text, day, "work", rows)
}

func rootObserveOwnerRowsWithDomain(t *testing.T, a *app, text, day, domain string, rows map[int]string) string {
	t.Helper()
	evs := make([]entry.Evidence, 0, len(rows))
	for n, quote := range rows {
		evs = append(evs, rootOwnerEvidence(day, n, quote))
	}
	in := &entry.Entry{
		Facet: entry.Interaction, Grain: entry.Action, Text: text, Status: entry.Candidate, Domain: domain,
		Evidence: evs,
	}
	a.c.St.Lock()
	defer a.c.St.Unlock()
	return a.c.Observe(in, "test-run")
}

func recallOwnerIDs(t *testing.T, a *app, query, sessionID string, itemIDs ...string) []string {
	t.Helper()
	a.c.St.Lock()
	a.c.Publish()
	a.c.St.Unlock()
	a.rebuildRecallIndexAfterPublish(a.c.Live.Snapshot().State)

	raw, err := json.Marshal(memsrc.RecallRequest{
		Contribution: memorySourceID, SessionID: sessionID, Trigger: "turn_open",
		Domain: "work", Query: query, ItemIDs: itemIDs,
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.memory(context.Background(), "recall", raw)
	if err != nil {
		t.Fatalf("memory.recall: %v", err)
	}
	resp, ok := out.(*memsrc.RecallResponse)
	if !ok {
		t.Fatalf("unexpected recall response type %T", out)
	}
	ids := make([]string, 0, len(resp.Items))
	for _, item := range resp.Items {
		ids = append(ids, item.ID)
	}
	return ids
}

func containsID(ids []string, want string) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}

func TestOwnerRestatementListAndRecallThenRemarkBlocksAgain(t *testing.T) {
	a, _ := newDispositionApp(t, nil)
	a.c.Loc = time.UTC
	a.c.Now = func() time.Time { return time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC) }
	text := "Keep deployment notes concise and factual"
	oldID := rootObserveOwner(t, a, text, "2026-12-28", 1, text)
	if oldID == "" {
		t.Fatal("initial observation rejected")
	}
	if _, err := a.c.MarkWrongLiveDelta([]string{oldID}, "user", "synthetic wrong mark"); err != nil {
		t.Fatal(err)
	}
	if ok, err := a.c.TryDrainLiveDelta(); err != nil || !ok {
		t.Fatalf("drain old mark ok=%v err=%v", ok, err)
	}

	newID := rootObserveOwner(t, a, text, "2026-12-30", 2, text+" latest wording")
	if newID == "" || newID == oldID {
		t.Fatalf("restatement ID=%q old=%q", newID, oldID)
	}
	a.c.St.Lock()
	a.c.Publish()
	a.c.St.Unlock()

	raw, _ := json.Marshal(correctionListArgs{State: "pending", Limit: 50})
	listText, err := a.callTool(context.Background(), "enkeep_correction_list", raw)
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Items []struct {
			CorrectionID string `json:"correction_id"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(listText), &list); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range list.Items {
		if item.CorrectionID == newID {
			found = true
		}
		if item.CorrectionID == oldID {
			t.Fatalf("retired old ID %s appeared in pending list", oldID)
		}
	}
	if !found {
		t.Fatalf("new restatement missing from pending list: %s", listText)
	}

	st := a.dispositionSnapshot()
	if entryTombstoned(st, st.Entries[newID], excludedContactSet{}, a.sharedRejectedLineages()) {
		t.Fatal("recall/read path blocked the released restatement")
	}
	if !store.IsCurrentLineageBlocked(st.Entries[oldID], oldID, st.WrongLineages) {
		t.Fatal("old entry was not blocked by wrong lineage")
	}

	a.c.Now = func() time.Time { return time.Date(2026, 12, 30, 11, 0, 0, 0, time.UTC) }
	if _, err := a.c.MarkWrongLiveDelta([]string{newID}, "user", "new synthetic wrong mark"); err != nil {
		t.Fatal(err)
	}
	pendingBeforeDrain := a.dispositionSnapshot()
	if !store.IsCurrentLineageBlocked(pendingBeforeDrain.Entries[newID], newID, pendingBeforeDrain.WrongLineages) {
		t.Fatal("undrained remark did not block the new entry")
	}
	if entryTombstoned(pendingBeforeDrain, pendingBeforeDrain.Entries[newID], excludedContactSet{}, pendingBeforeDrain.WrongLineages) == false {
		t.Fatal("recall did not block undrained remark")
	}
	listText, err = a.callTool(context.Background(), "enkeep_correction_list", raw)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(listText, newID) {
		t.Fatalf("pending list still contains remarked ID before drain: %s", listText)
	}

	if ok, err := a.c.TryDrainLiveDelta(); err != nil || !ok {
		t.Fatalf("drain new mark ok=%v err=%v", ok, err)
	}
	st = a.dispositionSnapshot()
	if !store.IsCurrentLineageBlocked(st.Entries[newID], newID, st.WrongLineages) {
		t.Fatal("drained remark did not block the new entry")
	}
}

func TestOwnerRestatementWithoutEvidenceIDsReachesListAndRecall(t *testing.T) {
	for _, ledgerOnly := range []bool{true, false} {
		name := "text_only"
		if ledgerOnly {
			name = "ledger_only"
		}
		t.Run(name, func(t *testing.T) {
			a, _ := newDispositionApp(t, nil)
			a.c.Loc = time.UTC
			a.c.Now = func() time.Time { return time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC) }
			text := "Keep deployment notes concise and factual"
			ledgerRef := ""
			if ledgerOnly {
				ledgerRef = "lr-restatement-without-evidence-ids"
			}
			oldID := rootObserveOwner(t, a, text, "2026-12-28", 1, text)
			markedAt := "2026-12-29T10:00:00Z"
			ts := entry.LineageTombstone{MarkedAt: markedAt, MarkedBy: "user"}
			if ledgerOnly {
				ts.LedgerRef = ledgerRef
			} else {
				ts.TextFingerprint = text
			}

			a.c.St.Lock()
			old := a.c.St.S.Entries[oldID]
			old.LedgerRef = ledgerRef
			old.MarkWrong(entry.Verdict{Mark: "wrong", At: markedAt, By: "user"})
			a.c.St.S.RememberWrongLineage(ts)
			if err := a.c.St.Save(); err != nil {
				a.c.St.Unlock()
				t.Fatal(err)
			}
			a.c.St.Unlock()

			day := "2026-12-30"
			in := &entry.Entry{
				Facet: entry.Interaction, Grain: entry.Action, Text: text, Status: entry.Candidate,
				LedgerRef: ledgerRef,
				Evidence: []entry.Evidence{
					rootOwnerEvidence(day, 2, text+" latest wording"),
					rootOwnerEvidence(day, 3, text+" another direct wording"),
				},
			}
			a.c.St.Lock()
			newID := a.c.Observe(in, "test-run")
			a.c.St.Unlock()
			if newID == "" || newID == oldID {
				t.Fatalf("restatement ID=%q old=%q", newID, oldID)
			}

			a.c.St.Lock()
			a.c.Publish()
			a.c.St.Unlock()
			st := a.dispositionSnapshot()
			if store.IsCurrentLineageBlocked(st.Entries[newID], newID, st.WrongLineages) {
				t.Fatal("read path blocked the released restatement without evidence IDs")
			}
			if got := st.Entries[oldID]; got == nil || got.Live() {
				t.Fatalf("old entry revived: %+v", got)
			}
			if got := st.Entries[newID]; got == nil || len(got.Evidence) != 2 {
				t.Fatalf("new entry did not carry only its two new evidence rows: %+v", got)
			} else {
				for _, ev := range got.Evidence {
					if ev.Day != day {
						t.Fatalf("old evidence carried into restatement: %+v", ev)
					}
				}
			}

			a.c.St.Lock()
			a.c.Publish()
			if err := a.c.St.Save(); err != nil {
				a.c.St.Unlock()
				t.Fatal(err)
			}
			a.c.St.Unlock()
			raw, _ := json.Marshal(correctionListArgs{State: "pending", Limit: 50})
			listText, err := a.callTool(context.Background(), "enkeep_correction_list", raw)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(listText, newID) {
				t.Fatalf("released restatement missing from pending list: %s", listText)
			}
			if ids := recallOwnerIDs(t, a, text, "sess-no-evidence-ids", newID); !containsID(ids, newID) {
				t.Fatalf("real recall omitted released restatement: %v", ids)
			}
		})
	}
}

func TestOwnerRestatementSharedLedgerTombstoneSameDayAndNextDay(t *testing.T) {
	for _, day := range []string{"2026-12-29", "2026-12-30"} {
		t.Run(day, func(t *testing.T) {
			a, _ := newDispositionApp(t, nil)
			a.c.Loc = time.UTC
			a.c.Now = func() time.Time { return time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC) }
			text := "Shared ledger tombstone must not block a restatement"
			oldID := rootObserveOwner(t, a, text, "2026-12-28", 1, text)
			if _, err := a.c.MarkWrongLiveDelta([]string{oldID}, "user", "wrong"); err != nil {
				t.Fatal(err)
			}
			if ok, err := a.c.TryDrainLiveDelta(); err != nil || !ok {
				t.Fatalf("drain ok=%v err=%v", ok, err)
			}
			newID := rootObserveOwner(t, a, text, day, 2, text+" restated")
			if newID == "" {
				t.Fatal("restatement blocked")
			}
			a.c.St.Lock()
			a.c.Publish()
			a.c.St.Unlock()
			st := a.dispositionSnapshot()
			if entryTombstoned(st, st.Entries[newID], excludedContactSet{}, a.sharedRejectedLineages()) {
				t.Fatalf("shared ledger tombstone blocked %s on %s", newID, day)
			}
		})
	}
}

func TestOwnerRestatementRealRecallSameDayAndNextDay(t *testing.T) {
	for _, day := range []string{"2026-12-29", "2026-12-30"} {
		t.Run(day, func(t *testing.T) {
			a, _ := newDispositionApp(t, nil)
			a.c.Loc = time.UTC
			a.c.Now = func() time.Time { return time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC) }
			text := "deployment notes concise factual"
			oldID := rootObserveOwner(t, a, text, "2026-12-28", 1, text)
			if oldID == "" {
				t.Fatal("initial observation rejected")
			}
			if _, err := a.c.MarkWrongLiveDelta([]string{oldID}, "user", "synthetic wrong mark"); err != nil {
				t.Fatal(err)
			}
			if ok, err := a.c.TryDrainLiveDelta(); err != nil || !ok {
				t.Fatalf("drain old mark ok=%v err=%v", ok, err)
			}

			newID := rootObserveOwnerWorkRows(t, a, text, day, map[int]string{
				2: text + " latest wording",
				3: text + " another direct wording",
			})
			if newID == "" || newID == oldID {
				t.Fatalf("restatement ID=%q old=%q", newID, oldID)
			}
			ids := recallOwnerIDs(t, a, text, "sess-before", newID)
			if !containsID(ids, newID) {
				t.Fatalf("real recall omitted released restatement %s: %v", newID, ids)
			}
			if containsID(ids, oldID) {
				t.Fatalf("real recall returned retired original %s: %v", oldID, ids)
			}

			a.c.Now = func() time.Time { return time.Date(2026, 12, 30, 11, 0, 0, 0, time.UTC) }
			if _, err := a.c.MarkWrongLiveDelta([]string{newID}, "user", "new synthetic wrong mark"); err != nil {
				t.Fatal(err)
			}
			if ok, err := a.c.TryDrainLiveDelta(); err != nil || !ok {
				t.Fatalf("drain remark ok=%v err=%v", ok, err)
			}
			ids = recallOwnerIDs(t, a, text, "sess-after", newID)
			if containsID(ids, newID) || containsID(ids, oldID) {
				t.Fatalf("real recall returned a blocked lineage after remark: %v", ids)
			}
		})
	}
}

func TestReleasedRBlockedByLaterSameTextEntryMark(t *testing.T) {
	a, _ := newDispositionApp(t, nil)
	a.c.Loc = time.UTC
	a.c.Now = func() time.Time { return time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC) }
	text := "Keep deployment notes concise and factual"
	oldID := rootObserveOwnerWorkRows(t, a, text, "2026-12-28", map[int]string{2: text + " old", 3: text + " old again"})
	if _, err := a.c.MarkWrongLiveDelta([]string{oldID}, "user", "wrong"); err != nil {
		t.Fatal(err)
	}
	if ok, err := a.c.TryDrainLiveDelta(); err != nil || !ok {
		t.Fatalf("drain ok=%v err=%v", ok, err)
	}
	newID := rootObserveOwnerWorkRows(t, a, text, "2026-12-30", map[int]string{4: text + " new", 5: text + " newer"})
	if ids := recallOwnerIDs(t, a, text, "sess-r-before", newID); !containsID(ids, newID) {
		t.Fatalf("R missing before later mark: %v", ids)
	}
	other := "i-other-same-text"
	a.c.St.Lock()
	a.c.St.S.Entries[other] = &entry.Entry{ID: other, Facet: entry.Interaction, Grain: entry.Action, Text: text,
		Status: entry.Stable, Origin: entry.Behavior, Evidence: []entry.Evidence{rootOwnerEvidence("2026-12-29", 8, text+" other")}}
	a.c.St.Unlock()
	if _, err := a.c.MarkWrongLiveDelta([]string{other}, "user", "separate same-text mark"); err != nil {
		t.Fatal(err)
	}
	if ids := recallOwnerIDs(t, a, text, "sess-r-pending-mark", newID); containsID(ids, newID) {
		t.Fatalf("R returned with pending later same-text mark: %v", ids)
	}
	if ok, err := a.c.TryDrainLiveDelta(); err != nil || !ok {
		t.Fatalf("drain later mark ok=%v err=%v", ok, err)
	}
	if ids := recallOwnerIDs(t, a, text, "sess-r-after-mark", newID); containsID(ids, newID) {
		t.Fatalf("R returned after later same-text mark: %v", ids)
	}
}

func TestOwnerRestatementOwnerLocationAcrossMidnightRecall(t *testing.T) {
	oldLocal := time.Local
	time.Local = time.UTC
	defer func() { time.Local = oldLocal }()
	a, _ := newDispositionApp(t, nil)
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Skipf("location unavailable: %v", err)
	}
	a.c.Loc = loc
	now := time.Date(2026, 12, 30, 18, 0, 0, 0, time.UTC)
	a.c.Now = func() time.Time { return now }
	text := "Keep deployment notes concise and factual"
	oldID := rootObserveOwnerWorkRows(t, a, text, "2026-12-30", map[int]string{2: text + " old", 3: text + " old again"})
	if _, err := a.c.MarkWrongLiveDelta([]string{oldID}, "user", "midnight mark"); err != nil {
		t.Fatal(err)
	}
	if ok, err := a.c.TryDrainLiveDelta(); err != nil || !ok {
		t.Fatalf("drain ok=%v err=%v", ok, err)
	}
	newID := rootObserveOwnerWorkRows(t, a, text, "2026-12-31", map[int]string{4: text + " new", 5: text + " newer"})
	if newID == "" || newID == oldID {
		t.Fatalf("midnight restatement id=%q old=%q", newID, oldID)
	}
	if got := a.dispositionSnapshot().Entries[newID]; got == nil || !entry.HasOwnerRelease(got) {
		t.Fatalf("R missing release: %+v", got)
	}
	a.syncLedgerRejection("lr-earlier-date-only", nil, "", "user", "2026-12-30", "earlier date-only mark", "")
	if ids := recallOwnerIDs(t, a, text, "sess-midnight-recall", newID); !containsID(ids, newID) {
		t.Fatalf("cross-midnight R blocked in recall: %v", ids)
	}
}

func TestExternalTombstoneMatchingCoversEntryRelationsAndNearScope(t *testing.T) {
	a, _ := newDispositionApp(t, nil)
	text := "Keep deployment notes short and factual before every release"
	for _, tc := range []struct {
		name   string
		ids    []string
		member bool
		merged bool
		near   bool
	}{
		{name: "entry_id", ids: []string{"i-external-target"}},
		{name: "member_id", ids: []string{"i-external-member"}, member: true},
		{name: "merged_into", ids: []string{"i-external-merged"}, merged: true},
		{name: "near_scope", near: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := &entry.Entry{ID: "i-external-target", Facet: entry.Interaction, Grain: entry.Action,
				Text: text, Object: "deployment"}
			if tc.member {
				e.Members = []string{"i-external-member"}
			}
			if tc.merged {
				e.MergedInto = "i-external-merged"
			}
			ts := entry.LineageTombstone{EvidenceIDs: tc.ids, MarkedAt: "2026-12-30T10:00:00Z"}
			if tc.near {
				ts.TextFingerprint = text + " always"
				ts.NearScope = store.EntryObjectScope(e)
			}
			if !store.IsEntrySuppressedByTombstones(e, e.ID, []entry.LineageTombstone{ts}) {
				t.Fatal("test tombstone does not match through the shared lineage matcher")
			}
			if !entryTombstoned(a.c.St.S, e, excludedContactSet{}, []entry.LineageTombstone{ts}) {
				t.Fatal("external tombstone did not block through recall predicate")
			}
		})
	}
}

func TestExternalEmptyTextTombstoneDoesNotBlockUnrelatedRecall(t *testing.T) {
	a, _ := newDispositionApp(t, nil)
	a.c.Loc = time.UTC
	a.c.Now = func() time.Time { return time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC) }
	targetText := "Keep deployment checklist explicit"
	unrelatedText := "Review release notes before deployment"
	targetID := rootObserveOwnerWorkRows(t, a, targetText, "2026-12-29", map[int]string{
		2: targetText + " direct wording",
		3: targetText + " second wording",
	})
	unrelatedID := rootObserveOwnerWorkRows(t, a, unrelatedText, "2026-12-29", map[int]string{
		4: unrelatedText + " direct wording",
		5: unrelatedText + " second wording",
	})
	a.c.St.Lock()
	a.c.St.S.Entries[targetID].LedgerRef = "lr-empty-text-lineage"
	a.c.St.Unlock()
	if ids := recallOwnerIDs(t, a, targetText, "sess-empty-text-before", targetID); !containsID(ids, targetID) {
		t.Fatalf("target missing before rejection: %v", ids)
	}
	if ids := recallOwnerIDs(t, a, unrelatedText, "sess-unrelated-before", unrelatedID); !containsID(ids, unrelatedID) {
		t.Fatalf("unrelated entry missing before rejection: %v", ids)
	}

	a.syncLedgerRejection("lr-empty-text-lineage", nil, "", "user", "2026-12-30", "synthetic empty-text rejection", "")
	if ids := recallOwnerIDs(t, a, targetText, "sess-empty-text-after", targetID); containsID(ids, targetID) {
		t.Fatalf("same-ledger entry was not blocked: %v", ids)
	}
	if ids := recallOwnerIDs(t, a, unrelatedText, "sess-unrelated-after", unrelatedID); !containsID(ids, unrelatedID) {
		t.Fatalf("empty fingerprint blocked unrelated recall: %v", ids)
	}
}

func TestOwnerRestatementLaterLedgerRejectionBlocksEntry(t *testing.T) {
	a, _ := newDispositionApp(t, nil)
	a.c.Loc = time.UTC
	a.c.Now = func() time.Time { return time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC) }
	text := "Later ledger rejection blocks the restatement"
	oldID := rootObserveOwner(t, a, text, "2026-12-28", 1, text)
	if _, err := a.c.MarkWrongLiveDelta([]string{oldID}, "user", "wrong"); err != nil {
		t.Fatal(err)
	}
	if ok, err := a.c.TryDrainLiveDelta(); err != nil || !ok {
		t.Fatal(err)
	}
	newID := rootObserveOwnerWorkRows(t, a, text, "2026-12-30", map[int]string{
		2: text + " restated",
		3: text + " again",
	})
	if ids := recallOwnerIDs(t, a, text, "sess-before", newID); !containsID(ids, newID) {
		t.Fatalf("real recall omitted released restatement before later ledger rejection: %v", ids)
	}
	a.syncLedgerRejection("lr-later", nil, text, "user", "2026-12-31", "later", "op")
	a.openLedger(a.c.St.Dir)
	ledgerTS := a.ledgerSnapshot().RejectedLineages
	if len(ledgerTS) == 0 {
		t.Fatal("ledger rejection was not persisted")
	}
	st := a.c.St.S
	e := st.Entries[newID]
	if e == nil {
		t.Fatal("new entry missing from primary state")
	}
	t.Logf("ledger=%d wrong=%d", len(ledgerTS), len(st.WrongLineages))
	ids := recallOwnerIDs(t, a, text, "sess-ledger-after", newID)
	if containsID(ids, newID) {
		t.Fatalf("real recall returned restatement blocked by later ledger rejection: %v", ids)
	}
}
