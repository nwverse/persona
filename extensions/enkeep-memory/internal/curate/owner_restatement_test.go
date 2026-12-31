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
	now    time.Time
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
	h := &ownerRestatementHarness{t: t, st: st, markAt: now, now: now, oldDay: "2026-12-01", newDay: "2026-12-02", quote: "Keep the release notes short and factual"}
	h.oldID = EntryID(entry.Interaction, entry.Action, h.quote, "")
	h.c = &Curator{
		St:   st,
		Cfg:  Defaults(),
		Loc:  loc,
		Now:  func() time.Time { return h.now },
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
	h.now = h.now.Add(time.Minute)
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
	h.markWrong(true)
	newID := "i-overlay-released"
	in := &entry.Entry{
		ID: newID, Facet: entry.Interaction, Grain: entry.Action, Text: h.quote,
		Status: entry.Candidate, Evidence: []entry.Evidence{
			ownerEvidence("chats/persona-main", "2026-12-02", 2, h.quote+" latest", entry.WhoSelf),
		},
	}
	entry.SetOwnerRelease(in, h.markAt.Add(time.Hour).Format(time.RFC3339Nano), "2026-12-02")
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
	h.markWrong(false)
	id := h.observe("2026-12-03", 2, h.quote, "chats/persona-main")
	if id == "" || id == h.oldID {
		t.Fatalf("pending-mark restatement ID=%q old=%q", id, h.oldID)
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

func slicesContainsString(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

func TestReleasedRUnchangedByOldEvidenceOrRelay(t *testing.T) {
	h := newOwnerRestatementHarness(t, time.UTC)
	h.seedOld(1)
	h.markWrong(true)
	r := h.observe("2026-12-03", 2, h.quote, "chats/persona-main")
	before := h.entry(r)
	evCount, evLen := before.Count, len(before.Evidence)

	incoming := func(ev entry.Evidence) *entry.Entry {
		return &entry.Entry{Facet: entry.Interaction, Grain: entry.Action, Text: h.quote, Status: entry.Candidate, Evidence: []entry.Evidence{ev}}
	}
	oldEv := ownerEvidence("chats/persona-main", h.oldDay, 1, h.quote, entry.WhoSelf)
	relayEv := ownerEvidence("chats/persona-main", "2026-12-03", 3, h.quote, "person:other")
	h.st.Lock()
	oldID := h.c.Observe(incoming(oldEv), "test-run")
	relayID := h.c.Observe(incoming(relayEv), "test-run")
	h.st.Unlock()
	if oldID != "" || relayID != "" {
		t.Fatalf("old evidence id=%q relay id=%q was admitted", oldID, relayID)
	}
	after := h.entry(r)
	if after.Count != evCount || len(after.Evidence) != evLen {
		t.Fatalf("R changed count %d->%d evidence %d->%d", evCount, after.Count, evLen, len(after.Evidence))
	}
}

func TestDailyTwoSegmentsReusePendingRestatement(t *testing.T) {
	h := newOwnerRestatementHarness(t, time.UTC)
	h.seedOld(1)
	h.markWrong(false)
	_, _, _ = h.c.EffectiveState(h.st.S) // Prime the overlay cache before in-place writes.
	first := h.observe("2026-12-03", 2, h.quote, "chats/persona-main")
	if first == "" || first == h.oldID {
		t.Fatalf("first restatement=%q old=%q", first, h.oldID)
	}
	h.now = h.now.Add(time.Minute)
	probe := &entry.Entry{Facet: entry.Interaction, Grain: entry.Action, Text: h.quote, Status: entry.Candidate,
		Evidence: []entry.Evidence{ownerEvidence("chats/persona-main", "2026-12-03", 3, h.quote+" another", entry.WhoSelf)}}
	decision := h.c.wrongLineageDecision(probe, EntryID(probe.Facet, probe.Grain, probe.Text, ""), true)
	if decision.Blocked || decision.NewID != first || decision.ReleaseAt != "" {
		t.Fatalf("same-pass landing decision=%+v want existing R=%s without a new release", decision, first)
	}
	second := h.observe("2026-12-03", 3, h.quote, "chats/persona-main")
	if second != first {
		t.Fatalf("second=%q first=%q; want same R", second, first)
	}
	if ok, err := h.c.TryDrainLiveDelta(); err != nil || !ok {
		t.Fatalf("drain pending mark ok=%v err=%v", ok, err)
	}
	h.st.Lock()
	defer h.st.Unlock()
	live := 0
	for id, e := range h.st.S.Entries {
		if e != nil && e.Text == h.quote && e.Live() {
			live++
			if id != first {
				t.Fatalf("unexpected live restatement %s", id)
			}
		}
	}
	if live != 1 {
		t.Fatalf("live same-text entries=%d, want 1", live)
	}
}

func TestBlockedNewClassStandaloneForReleasedAction(t *testing.T) {
	h := newOwnerRestatementHarness(t, time.UTC)
	const parentText = "Keep release checks complete"
	parent := &entry.Entry{ID: "old-blocked-parent", Facet: entry.Interaction, Grain: entry.Class, Text: parentText, Object: "release"}
	ts := store.WrongLineageForEntry(parent)
	a := &entry.Entry{ID: "released-action", Facet: entry.Interaction, Grain: entry.Action, Text: "Ship the release", Status: entry.Candidate}
	entry.SetOwnerRelease(a, "2026-12-03T10:00:00Z", "2026-12-03")
	h.st.Lock()
	h.st.S.Entries[a.ID] = a
	h.st.S.WrongLineages = []entry.LineageTombstone{ts}
	run := &store.Run{ID: "run-standalone", Counts: map[string]int{}}
	h.c.newClass(a, &consNew{Text: parentText}, map[string]string{}, run)
	h.st.Unlock()
	if got := h.entry(a.ID); got == nil || !slicesContainsString(got.Flags, flagStandalone) {
		t.Fatalf("released action was not kept standalone: %+v", got)
	}
}

func TestRestoreOnlyNamedSameTextEntryAndReuseIt(t *testing.T) {
	h := newOwnerRestatementHarness(t, time.UTC)
	h.seedOld(1)
	bID := "i-same-text-b"
	h.st.Lock()
	h.st.S.Entries[bID] = &entry.Entry{ID: bID, Facet: entry.Interaction, Grain: entry.Action, Text: h.quote,
		Status: entry.Stable, Origin: entry.Behavior, First: h.oldDay, Last: h.oldDay}
	h.st.Unlock()
	for _, id := range []string{h.oldID, bID} {
		h.st.Lock()
		_, err := h.c.MarkWrongBy(id, "assistant", "two independent wrong marks")
		h.st.Unlock()
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.c.RestoreLiveDelta([]string{h.oldID}, "user", "restore A"); err != nil {
		t.Fatal(err)
	}
	eff, _, _ := h.c.EffectiveState(h.st.S)
	if a := eff.Entries[h.oldID]; a == nil || !a.Live() {
		t.Fatalf("A not live before drain: %+v", a)
	}
	if b := eff.Entries[bID]; b == nil || b.Live() {
		t.Fatalf("B revived before drain: %+v", b)
	}
	if ok, err := h.c.TryDrainLiveDelta(); err != nil || !ok {
		t.Fatalf("drain restore ok=%v err=%v", ok, err)
	}
	a := h.entry(h.oldID)
	_, released := entry.OwnerReleaseValue(a)
	if a == nil || !a.Live() || !released {
		t.Fatalf("A not restored with release: %+v", a)
	}
	if b := h.entry(bID); b == nil || b.Live() {
		t.Fatalf("B revived after drain: %+v", b)
	}
	if id := h.observe("2026-12-03", 2, h.quote, "chats/persona-main"); id != h.oldID {
		t.Fatalf("new evidence id=%q want restored A=%q", id, h.oldID)
	}
}

func TestRestoreReleasedRKeepsOriginalARetired(t *testing.T) {
	h := newOwnerRestatementHarness(t, time.UTC)
	h.seedOld(1)
	h.markWrong(true)
	r := h.observe("2026-12-03", 2, h.quote, "chats/persona-main")
	if r == "" || r == h.oldID {
		t.Fatalf("restatement=%q", r)
	}
	if _, err := h.c.RestoreLiveDelta([]string{r}, "user", "restore R"); err != nil {
		t.Fatal(err)
	}
	if ok, err := h.c.TryDrainLiveDelta(); err != nil || !ok {
		t.Fatalf("drain ok=%v err=%v", ok, err)
	}
	if a := h.entry(h.oldID); a == nil || a.Live() {
		t.Fatalf("old A revived when R restored: %+v", a)
	}
	if got := h.entry(r); got == nil || !got.Live() {
		t.Fatalf("R not live: %+v", got)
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
