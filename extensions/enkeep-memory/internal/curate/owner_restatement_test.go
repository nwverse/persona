package curate

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

type ownerRestatementHarness struct {
	t      *testing.T
	st     *store.Store
	c      *Curator
	logs   []string
	oldID  string
	markAt time.Time
	oldDay string
	newDay string
	quote  string
}

func newOwnerRestatementHarness(t *testing.T, loc *time.Location) *ownerRestatementHarness {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	h := &ownerRestatementHarness{t: t, st: st, markAt: now, oldDay: "2026-12-01", newDay: "2026-12-02", quote: "Keep the release notes short and factual"}
	h.oldID = EntryID(entry.Interaction, entry.Action, h.quote, "")
	h.c = &Curator{
		St:   st,
		Cfg:  Defaults(),
		Loc:  loc,
		Now:  func() time.Time { return now },
		Live: &Live{},
		Logf: func(format string, args ...any) { h.logs = append(h.logs, fmt.Sprintf(format, args...)) },
	}
	return h
}

func ownerEvidence(ref, day string, n int, quote string, who string) entry.Evidence {
	ev := entry.Evidence{
		Source:       entry.SrcAssistant,
		Ref:          ref,
		Day:          day,
		N:            n,
		Who:          entry.WhoSelf,
		Role:         "user",
		SessionClass: entry.SessionDirectHuman,
		Quote:        quote,
	}
	if who != entry.WhoSelf {
		ev.Who = who
	}
	return ev
}

func (h *ownerRestatementHarness) seedOld(n int) {
	h.t.Helper()
	e := &entry.Entry{
		ID: h.oldID, Facet: entry.Interaction, Grain: entry.Action, Text: h.quote,
		Status: entry.Stable, Origin: entry.Behavior, Count: 1, First: h.oldDay, Last: h.oldDay,
		Evidence: []entry.Evidence{ownerEvidence("chats/persona-main", h.oldDay, n, h.quote, entry.WhoSelf)},
	}
	h.st.Lock()
	h.st.S.Entries[h.oldID] = e
	if err := h.st.Save(); err != nil {
		h.st.Unlock()
		h.t.Fatalf("save old entry: %v", err)
	}
	h.st.Unlock()
}

func (h *ownerRestatementHarness) markWrong(drain bool) string {
	h.t.Helper()
	ev, err := h.c.MarkWrongLiveDelta([]string{h.oldID}, "user", "synthetic wrong mark")
	if err != nil {
		h.t.Fatalf("MarkWrongLiveDelta: %v", err)
	}
	if drain {
		ok, err := h.c.TryDrainLiveDelta()
		if err != nil {
			h.t.Fatalf("drain mark wrong: %v", err)
		}
		if !ok {
			h.t.Fatal("drain did not acquire lock")
		}
	}
	return ev.At
}

func (h *ownerRestatementHarness) observe(day string, n int, quote string, ref string) string {
	h.t.Helper()
	in := &entry.Entry{
		Facet: entry.Interaction, Grain: entry.Action, Text: h.quote,
		Status: entry.Candidate, Origin: entry.Behavior,
		Evidence: []entry.Evidence{ownerEvidence(ref, day, n, quote, entry.WhoSelf)},
	}
	h.st.Lock()
	id := h.c.Observe(in, "test-run")
	h.st.Unlock()
	return id
}

func (h *ownerRestatementHarness) entry(id string) *entry.Entry {
	h.st.Lock()
	defer h.st.Unlock()
	return h.st.S.Entries[id]
}

func (h *ownerRestatementHarness) logged(reason string) bool {
	for _, line := range h.logs {
		if strings.Contains(line, reason) {
			return true
		}
	}
	return false
}

func TestOwnerRestatementSameAndNextDayCreatesStableNewEntry(t *testing.T) {
	for _, day := range []string{"2026-12-02", "2026-12-03"} {
		t.Run(day, func(t *testing.T) {
			h := newOwnerRestatementHarness(t, time.UTC)
			h.seedOld(1)
			h.markWrong(true)
			newID := h.observe(day, 2, h.quote+" with the latest wording", "chats/persona-main")
			if newID == "" || newID == h.oldID {
				t.Fatalf("new ID = %q old = %q", newID, h.oldID)
			}
			old := h.entry(h.oldID)
			if old == nil || old.Status != entry.Retired || old.Live() {
				t.Fatalf("old entry not retired: %+v", old)
			}
			fresh := h.entry(newID)
			if fresh == nil || !fresh.Live() {
				t.Fatalf("new entry missing or dead: %+v", fresh)
			}
			for _, ev := range fresh.Evidence {
				if ev.N == 1 && ev.Ref == "chats/persona-main" && ev.Quote == h.quote {
					t.Fatalf("old evidence carried into new entry: %+v", ev)
				}
			}
			if got := entry.FastHotDay(fresh); got != day {
				t.Fatalf("FastHotDay = %q, want %q", got, day)
			}
			thirdID := h.observe("2026-12-03", 3, h.quote+" again", "chats/persona-main")
			if thirdID != newID {
				t.Fatalf("third statement ID = %q, want stable %q", thirdID, newID)
			}
		})
	}
}

func TestOwnerRestatementRejectsReplayUnverifiedAndRelay(t *testing.T) {
	cases := []struct {
		name string
		ev   entry.Evidence
	}{
		{"same source replay", ownerEvidence("chats/persona-main", "2026-12-01", 1, "Keep the release notes short and factual", entry.WhoSelf)},
		{"unverified speaker", ownerEvidence("chats/persona-main", "2026-12-02", 2, "Keep the release notes short and factual", "")},
		{"assistant relay", func() entry.Evidence {
			ev := ownerEvidence("chats/persona-main", "2026-12-02", 2, "[转达原话] Keep the release notes short and factual", entry.WhoSelf)
			return ev
		}()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newOwnerRestatementHarness(t, time.UTC)
			h.seedOld(1)
			h.markWrong(true)
			in := &entry.Entry{Facet: entry.Interaction, Grain: entry.Action, Text: h.quote, Evidence: []entry.Evidence{tc.ev}}
			h.st.Lock()
			id := h.c.Observe(in, "test-run")
			h.st.Unlock()
			if id != "" {
				t.Fatalf("Observe accepted blocked evidence: %q", id)
			}
		})
	}
}

func TestOwnerRestatementRequiresEveryMatchingTombstone(t *testing.T) {
	h := newOwnerRestatementHarness(t, time.UTC)
	h.seedOld(1)
	other := &entry.Entry{
		ID: EntryID(entry.Interaction, entry.Action, h.quote, "other"), Facet: entry.Interaction, Grain: entry.Action,
		Text: h.quote, Status: entry.Stable, Origin: entry.Behavior, Count: 1, First: "2026-11-30", Last: "2026-11-30",
		Evidence: []entry.Evidence{ownerEvidence("chats/persona-other", "2026-12-02", 7, "other wording", entry.WhoSelf)},
	}
	h.st.Lock()
	h.st.S.Entries[other.ID] = other
	if err := h.st.Save(); err != nil {
		h.st.Unlock()
		t.Fatal(err)
	}
	h.st.Unlock()
	h.markWrong(true)
	h.c.Now = func() time.Time { return time.Date(2026, 12, 2, 11, 0, 0, 0, time.UTC) }
	// Give the second tombstone the current source location by marking that entry too.
	ev, err := h.c.MarkWrongLiveDelta([]string{other.ID}, "user", "second wrong mark")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.TryDrainLiveDelta(); err != nil {
		t.Fatal(err)
	}
	_ = ev
	blocked := ownerEvidence("chats/persona-other", "2026-12-02", 7, "other wording", entry.WhoSelf)
	in := &entry.Entry{Facet: entry.Interaction, Grain: entry.Action, Text: h.quote, Evidence: []entry.Evidence{blocked}}
	h.st.Lock()
	id := h.c.Observe(in, "test-run")
	h.st.Unlock()
	if id != "" {
		t.Fatalf("Observe passed one tombstone while another rejected it: %q", id)
	}
}

func TestOwnerRestatementOverlayAndDrainUseSameID(t *testing.T) {
	h := newOwnerRestatementHarness(t, time.UTC)
	h.seedOld(1)
	markedAt := h.markWrong(true)
	newID := store.RestatementID(h.oldID, markedAt, string(entry.Action))
	in := &entry.Entry{
		ID: newID, Facet: entry.Interaction, Grain: entry.Action, Text: h.quote,
		Status: entry.Candidate, Evidence: []entry.Evidence{
			ownerEvidence("chats/persona-main", "2026-12-02", 2, h.quote+" latest", entry.WhoSelf),
		},
	}
	if _, _, err := h.st.LiveDelta().Append(store.LiveDeltaEvent{
		Kind: store.LiveDeltaFastObserve, At: h.markAt.Add(time.Hour).Format(time.RFC3339),
		Day: "2026-12-02", Entry: in,
	}); err != nil {
		t.Fatal(err)
	}
	eff, _, _ := h.c.EffectiveState(h.st.S)
	if eff.Entries[newID] == nil {
		t.Fatal("overlay suppressed the released restatement before drain")
	}
	ok, err := h.c.TryDrainLiveDelta()
	if err != nil || !ok {
		t.Fatalf("drain ok=%v err=%v", ok, err)
	}
	if got := h.entry(newID); got == nil || !got.Live() {
		t.Fatalf("drained restatement missing or dead: %+v", got)
	}
}

func TestOwnerRestatementLocalDateComparesMarkedAt(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)
	h := newOwnerRestatementHarness(t, loc)
	h.seedOld(1)
	h.markWrong(true)
	if id := h.observe("2026-12-01", 2, h.quote+" local day before mark", "chats/persona-main"); id != "" {
		t.Fatalf("evidence before local marked day accepted: %q", id)
	}
	if id := h.observe("2026-12-02", 3, h.quote+" local same day as mark", "chats/persona-main"); id == "" {
		t.Fatal("same local day after UTC midnight should be accepted")
	}
}

func TestOwnerRestatementColdEvidenceReadAndMissingFailsClosed(t *testing.T) {
	for _, removeCold := range []bool{false, true} {
		name := "readable"
		if removeCold {
			name = "missing"
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv("ENKEEP_COLD_TIER", "on")
			dir := t.TempDir()
			st, err := store.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
			quote := "Cold tier evidence must stay available"
			oldID := EntryID(entry.Interaction, entry.Action, quote, "")
			old := &entry.Entry{
				ID: oldID, Facet: entry.Interaction, Grain: entry.Action, Text: quote,
				Status: entry.Dormant, Origin: entry.Behavior, Count: 1, First: "2026-09-01", Last: "2026-09-01",
				Evidence: []entry.Evidence{ownerEvidence("chats/persona-cold", "2026-09-01", 4, quote, entry.WhoSelf)},
			}
			st.Lock()
			st.S.Entries[oldID] = old
			if err := st.Save(); err != nil {
				st.Unlock()
				t.Fatal(err)
			}
			if err := st.Retier("2026-12-02"); err != nil {
				st.Unlock()
				t.Fatal(err)
			}
			st.Unlock()
			c := &Curator{St: st, Cfg: Defaults(), Loc: time.UTC, Now: func() time.Time { return now }, Live: &Live{},
				Logf: func(format string, args ...any) { t.Logf(format, args...) }}
			if _, err := c.MarkWrongLiveDelta([]string{oldID}, "user", "cold wrong mark"); err != nil {
				t.Fatal(err)
			}
			if removeCold {
				if err := os.RemoveAll(filepath.Join(dir, "cold")); err != nil {
					t.Fatal(err)
				}
			}
			in := &entry.Entry{Facet: entry.Interaction, Grain: entry.Action, Text: quote,
				Evidence: []entry.Evidence{ownerEvidence("chats/persona-cold", "2026-12-02", 5, quote+" restated", entry.WhoSelf)}}
			st.Lock()
			id := c.Observe(in, "test-run")
			st.Unlock()
			if removeCold {
				if id != "" {
					t.Fatalf("missing cold evidence allowed ID %q", id)
				}
			} else if id == "" || id == oldID {
				t.Fatalf("cold evidence read failed to release: id=%q old=%q", id, oldID)
			}
		})
	}
}

func TestOwnerRestatementExactQuoteNextDayAndNearTextShareID(t *testing.T) {
	h := newOwnerRestatementHarness(t, time.UTC)
	h.seedOld(1)
	h.markWrong(true)
	exactID := h.observe("2026-12-03", 2, h.quote, "chats/persona-main")
	if exactID == "" {
		t.Fatal("exact same quote on a later day was blocked")
	}
	nearQuote := strings.ToUpper(h.quote)
	near := &entry.Entry{
		Facet: entry.Interaction, Grain: entry.Action, Text: nearQuote,
		Evidence: []entry.Evidence{ownerEvidence("chats/persona-main", "2026-12-03", 3, nearQuote, entry.WhoSelf)},
	}
	h.st.Lock()
	nearID := h.c.Observe(near, "test-run")
	h.st.Unlock()
	if nearID != exactID {
		t.Fatalf("near restatement ID %q != stable ID %q", nearID, exactID)
	}
}

func TestOwnerRestatementRemarkSameDayUsesNewID(t *testing.T) {
	h := newOwnerRestatementHarness(t, time.UTC)
	h.seedOld(1)
	h.markWrong(true)
	first := h.observe("2026-12-02", 2, h.quote+" first restatement", "chats/persona-main")
	if first == "" {
		t.Fatal("first restatement blocked")
	}
	h.c.Now = func() time.Time { return time.Date(2026, 12, 2, 11, 0, 0, 0, time.UTC) }
	if _, err := h.c.MarkWrongLiveDelta([]string{first}, "user", "second wrong mark"); err != nil {
		t.Fatal(err)
	}
	if ok, err := h.c.TryDrainLiveDelta(); err != nil || !ok {
		t.Fatalf("drain remark ok=%v err=%v", ok, err)
	}
	second := h.observe("2026-12-02", 3, h.quote+" another place", "chats/persona-other")
	if second == "" || second == first {
		t.Fatalf("second restatement id=%q first=%q", second, first)
	}
	if got := h.entry(first); got == nil || got.Status != entry.Retired {
		t.Fatalf("first released entry not retired after remark: %+v", got)
	}
	if got := h.entry(h.oldID); got == nil || got.Status != entry.Retired {
		t.Fatalf("original entry not retired: %+v", got)
	}
	if got := h.entry(second); got == nil || !got.Live() {
		t.Fatalf("second restatement missing or dead: %+v", got)
	}
}

func TestOwnerRestatementPendingMarkVisibleBeforeAndAfterDrain(t *testing.T) {
	h := newOwnerRestatementHarness(t, time.UTC)
	h.seedOld(1)
	markedAt := h.markWrong(false)
	newID := store.RestatementID(h.oldID, markedAt, string(entry.Action))
	id := h.observe("2026-12-03", 2, h.quote, "chats/persona-main")
	if id != newID {
		t.Fatalf("pending-mark ID %q != %q", id, newID)
	}
	eff, _, _ := h.c.EffectiveState(h.st.S)
	if eff.Entries[id] == nil || !eff.Entries[id].Live() {
		t.Fatal("restatement hidden before drain")
	}
	if ok, err := h.c.TryDrainLiveDelta(); err != nil || !ok {
		t.Fatalf("drain ok=%v err=%v", ok, err)
	}
	if got := h.entry(id); got == nil || !got.Live() {
		t.Fatalf("restatement retired by draining the pending mark: %+v", got)
	}
}

func TestOwnerRestatementNewClassParentIsCreatedWithStableID(t *testing.T) {
	h := newOwnerRestatementHarness(t, time.UTC)
	parentText := "Build the release checklist before shipping"
	parentID := EntryID(entry.Interaction, entry.Class, parentText, "")
	parent := &entry.Entry{ID: parentID, Facet: entry.Interaction, Grain: entry.Class, Text: parentText,
		Status: entry.Stable, Origin: entry.Behavior, First: "2026-11-20", Last: "2026-11-20",
		Evidence: []entry.Evidence{ownerEvidence("chats/persona-main", "2026-11-20", 1, parentText, entry.WhoSelf)}}
	h.st.Lock()
	h.st.S.Entries[parentID] = parent
	if err := h.st.Save(); err != nil {
		h.st.Unlock()
		t.Fatal(err)
	}
	h.st.Unlock()
	if _, err := h.c.MarkWrongLiveDelta([]string{parentID}, "user", "parent wrong"); err != nil {
		t.Fatal(err)
	}
	if ok, err := h.c.TryDrainLiveDelta(); err != nil || !ok {
		t.Fatalf("drain parent mark ok=%v err=%v", ok, err)
	}
	act := &entry.Entry{ID: "new-action", Facet: entry.Interaction, Grain: entry.Action, Text: "Ship the release",
		Status: entry.Candidate, Evidence: []entry.Evidence{ownerEvidence("chats/persona-main", "2026-12-03", 2, parentText, entry.WhoSelf)}}
	run := &store.Run{ID: "run-parent", Counts: map[string]int{}}
	byKey := map[string]string{}
	h.st.Lock()
	h.st.S.Entries[act.ID] = act
	h.c.newClass(act, &consNew{Key: "parent", Text: parentText}, byKey, run)
	h.st.Unlock()
	newParent := byKey["parent"]
	if newParent == "" || newParent == parentID {
		t.Fatalf("new parent ID=%q old=%q", newParent, parentID)
	}
	got := h.entry(newParent)
	if got == nil || !got.Live() || got.Grain != entry.Class {
		t.Fatalf("new parent missing or wrong grain: %+v", got)
	}
	if !slicesContainsString(got.Members, act.ID) {
		t.Fatalf("action %s not filed under new parent %s: %v", act.ID, newParent, got.Members)
	}
}

func slicesContainsString(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

func TestRestoreRemarkKeepsOriginalRetiredAndMergesOriginalOnRestore(t *testing.T) {
	h := newOwnerRestatementHarness(t, time.UTC)
	h.seedOld(1)
	h.markWrong(true)
	r := h.observe("2026-12-03", 2, h.quote, "chats/persona-main")
	if r == "" {
		t.Fatal("restatement blocked")
	}
	h.c.Now = func() time.Time { return time.Date(2026, 12, 3, 11, 0, 0, 0, time.UTC) }
	if _, err := h.c.MarkWrongLiveDelta([]string{r}, "user", "remark wrong"); err != nil {
		t.Fatal(err)
	}
	if ok, err := h.c.TryDrainLiveDelta(); err != nil || !ok {
		t.Fatalf("drain remark ok=%v err=%v", ok, err)
	}
	if _, err := h.c.RestoreLiveDelta([]string{r}, "user", "restore remark"); err != nil {
		t.Fatal(err)
	}
	if ok, err := h.c.TryDrainLiveDelta(); err != nil || !ok {
		t.Fatalf("drain restore ok=%v err=%v", ok, err)
	}
	if got := h.entry(r); got == nil || !got.Live() {
		t.Fatalf("restatement not restored: %+v", got)
	}
	if got := h.entry(h.oldID); got == nil || got.Live() {
		t.Fatalf("original revived after remark restore: %+v", got)
	}

	if _, err := h.c.RestoreLiveDelta([]string{h.oldID}, "user", "restore original"); err != nil {
		t.Fatal(err)
	}
	eff, _, _ := h.c.EffectiveState(h.st.S)
	if got := eff.Entries[h.oldID]; got == nil || got.Live() {
		t.Fatalf("pending restore revived original alongside live successor before drain: %+v", got)
	}
	if got := eff.Entries[r]; got == nil || !got.Live() {
		t.Fatalf("successor missing in pending restore overlay: %+v", got)
	}
	if ok, err := h.c.TryDrainLiveDelta(); err != nil || !ok {
		t.Fatalf("drain original restore ok=%v err=%v", ok, err)
	}
	if got := h.entry(h.oldID); got == nil || got.Live() || got.Status != entry.Retired || got.MergedInto != r {
		t.Fatalf("original was not retired and merged into successor: %+v", got)
	}
	if got := h.entry(r); got == nil || !got.Live() {
		t.Fatalf("successor missing after original restore: %+v", got)
	}
}

func TestRestoreWrongLineagesMergesOriginalAndDoesNotRestoreIt(t *testing.T) {
	h := newOwnerRestatementHarness(t, time.UTC)
	h.seedOld(1)
	h.markWrong(true)
	r := h.observe("2026-12-03", 2, h.quote, "chats/persona-main")
	if r == "" || r == h.oldID {
		t.Fatalf("restatement ID=%q", r)
	}

	h.st.Lock()
	defer h.st.Unlock()
	a := h.st.S.Entries[h.oldID]
	spec := store.WrongLineageForEntry(a)
	if err := h.c.restoreWrongLineages([]entry.LineageTombstone{spec}, entry.Verdict{
		Mark: "right", At: "2026-12-03T11:00:00Z", By: "user",
	}); err != nil {
		t.Fatal(err)
	}
	got := h.st.S.Entries[h.oldID]
	if got == nil || got.Live() || got.Status != entry.Retired || got.MergedInto != r {
		t.Fatalf("original was restored instead of remaining merged: %+v", got)
	}
	if len(got.Verdicts) != 1 || got.Verdicts[0].Mark != "wrong" {
		t.Fatalf("restore verdict was appended after the merge: %+v", got.Verdicts)
	}
}

func TestRestoreWrongLineagesReturnsMergeErrorAndKeepsOriginalRetired(t *testing.T) {
	h := newOwnerRestatementHarness(t, time.UTC)
	h.seedOld(1)
	h.markWrong(true)
	r := h.observe("2026-12-03", 2, h.quote, "chats/persona-main")
	if r == "" || r == h.oldID {
		t.Fatalf("restatement ID=%q", r)
	}

	h.st.Lock()
	defer h.st.Unlock()
	a := h.st.S.Entries[h.oldID]
	a.Origin = entry.Seed // user-touched entries refuse automatic merges.
	spec := store.WrongLineageForEntry(a)
	err := h.c.restoreWrongLineages([]entry.LineageTombstone{spec}, entry.Verdict{Mark: "right", At: "2026-12-03T11:00:00Z", By: "user"})
	if err == nil {
		t.Fatal("expected merge failure")
	}
	got := h.st.S.Entries[h.oldID]
	if got == nil || got.Status != entry.Retired || got.MergedInto != "" || got.Live() {
		t.Fatalf("original changed after failed merge: %+v", got)
	}
}

func seedWrongLineageParent(h *ownerRestatementHarness, members int) string {
	h.t.Helper()
	const pid = "parent-with-wrong-members"
	h.st.Lock()
	defer h.st.Unlock()
	p := &entry.Entry{ID: pid, Facet: entry.Interaction, Grain: entry.Class, Text: "Keep release checks complete",
		Status: entry.Stable, Origin: entry.Behavior}
	h.st.S.Entries[pid] = p
	for i := 0; i < members; i++ {
		id := fmt.Sprintf("wrong-parent-member-%d", i)
		h.st.S.Entries[id] = &entry.Entry{ID: id, Facet: entry.Interaction, Grain: entry.Action,
			Text: fmt.Sprintf("member wording %d", i), Status: entry.Candidate, Origin: entry.Behavior, Parent: pid}
		p.Members = append(p.Members, id)
	}
	return pid
}

func TestWrongMemberDetachesOnlyThatMemberUntilAllWrong(t *testing.T) {
	h := newOwnerRestatementHarness(t, time.UTC)
	pid := seedWrongLineageParent(h, 3)
	for i := 0; i < 3; i++ {
		mid := fmt.Sprintf("wrong-parent-member-%d", i)
		if i == 0 {
			if _, err := h.c.MarkWrongLiveDelta([]string{mid}, "assistant", "member wrong"); err != nil {
				t.Fatal(err)
			}
			eff, _, _ := h.c.EffectiveState(h.st.S)
			if p := eff.Entries[pid]; p == nil || !p.Live() || len(p.Members) != 2 || slicesContainsString(p.Members, mid) {
				t.Fatalf("overlay retired or failed to detach parent member: %+v", p)
			}
			if ok, err := h.c.TryDrainLiveDelta(); err != nil || !ok {
				t.Fatalf("drain member mark ok=%v err=%v", ok, err)
			}
		} else {
			h.st.Lock()
			_, err := h.c.MarkWrongBy(mid, "assistant", "member wrong")
			h.st.Unlock()
			if err != nil {
				t.Fatal(err)
			}
		}
		p := h.entry(pid)
		if i < 2 {
			if p == nil || !p.Live() || len(p.Members) != 2-i || slicesContainsString(p.Members, mid) {
				t.Fatalf("parent after member %d: %+v", i, p)
			}
			if m := h.entry(mid); m == nil || m.Live() || m.Parent != "" {
				t.Fatalf("wrong member not retired and detached: %+v", m)
			}
		} else if p == nil || p.Live() || p.Status != entry.Retired {
			t.Fatalf("parent with all members wrong was not retired: %+v", p)
		}
	}
}

func TestWrongParentKeepsMembersAndBlocksOldParentWording(t *testing.T) {
	h := newOwnerRestatementHarness(t, time.UTC)
	pid := seedWrongLineageParent(h, 2)
	h.st.Lock()
	_, err := h.c.MarkWrongBy(pid, "assistant", "parent wrong")
	h.st.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if p := h.entry(pid); p == nil || p.Live() {
		t.Fatalf("wrong parent remained live: %+v", p)
	}
	for i := 0; i < 2; i++ {
		if m := h.entry(fmt.Sprintf("wrong-parent-member-%d", i)); m == nil || !m.Live() {
			t.Fatalf("member %d was retired with parent: %+v", i, m)
		}
	}
	p := h.entry(pid)
	candidate := &entry.Entry{Facet: p.Facet, Grain: entry.Class, Text: p.Text}
	cid := EntryID(candidate.Facet, candidate.Grain, candidate.Text, "")
	h.st.Lock()
	blocked := store.IsEntrySuppressedByTombstones(candidate, cid, h.st.S.WrongLineages)
	h.st.Unlock()
	if !blocked {
		t.Fatal("old parent wording can be assembled again despite its lineage tombstone")
	}
}

func TestAfterWrongClassDoesNotCarryActionEvidence(t *testing.T) {
	h := newOwnerRestatementHarness(t, time.UTC)
	a := &entry.Entry{ID: "action-no-evidence-class", Facet: entry.Interaction, Grain: entry.Action,
		Text: "Use a short class wording", Evidence: []entry.Evidence{ownerEvidence("chats/x", "2026-12-03", 1, "Use a short class wording", entry.WhoSelf)}}
	wrong := &entry.Entry{ID: "old-wrong-class", Facet: entry.Interaction, Grain: entry.Class, Text: "Old wrong class wording"}
	run := &store.Run{ID: "run-no-evidence", Counts: map[string]int{}}
	h.st.Lock()
	h.st.S.Entries[a.ID] = a
	h.st.S.Entries[wrong.ID] = wrong
	h.c.afterWrong(a, wrong, run)
	h.st.Unlock()
	for _, e := range h.st.S.Entries {
		if e != nil && e.Grain == entry.Class && e.Text == "Use a short class wording" {
			if len(e.Evidence) != 0 {
				t.Fatalf("class carried %d evidence rows", len(e.Evidence))
			}
			return
		}
	}
	t.Fatal("afterWrong did not create class")
}
