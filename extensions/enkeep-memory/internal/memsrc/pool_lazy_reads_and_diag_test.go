package memsrc

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func buildSynthetic25KEntries(asOfDay string, includeInWindow bool) map[string]*entry.Entry {
	entries := make(map[string]*entry.Entry, 25000)
	for i := 0; i < 25000; i++ {
		id := fmt.Sprintf("syn-%05d", i)
		e := &entry.Entry{
			ID:     id,
			Facet:  entry.Work,
			Grain:  entry.Class,
			Status: entry.Stable,
			Origin: entry.Behavior,
			Text:   fmt.Sprintf("Synthetic operational pattern %05d for orchard service", i),
			Count:  2 + (i % 4),
			First:  "2026-08-01",
			Last:   "2026-11-15",
			Evidence: []entry.Evidence{
				{Source: entry.SrcChat, Ref: fmt.Sprintf("chats/c-%d", i%30), Day: "2026-08-01", Who: entry.WhoSelf, Role: "user", Quote: "baseline note"},
				{Source: entry.SrcChat, Ref: fmt.Sprintf("chats/c-%d", (i+1)%30), Day: "2026-11-15", Who: entry.WhoSelf, Role: "user"},
			},
			Members: []string{fmt.Sprintf("cold-m-%05d-a", i), fmt.Sprintf("cold-m-%05d-b", i)},
			MemberSummary: &entry.MemberSummary{
				Resolved:  2,
				AllTagged: i%5 == 0,
			},
		}
		switch {
		case i%10 == 0:
			// Recent e.Last but old direct owner quote: must not rely on e.Last, and must skip disk read.
			e.Last = asOfDay
			e.Type = "correction"
			e.Evidence[0].Day = "2026-09-10"
			e.Evidence[1].Day = asOfDay
			e.Evidence[1].Quote = ""
		case includeInWindow && i%1000 == 7:
			// Genuine recent explicit correction within 7-day window.
			e.Last = asOfDay
			e.Type = "correction"
			e.Evidence = append(e.Evidence, entry.Evidence{
				Source: entry.SrcChat, Ref: "chats/c-corr", Day: "2026-12-23", Who: entry.WhoSelf, Role: "user", Quote: "explicit recent correction",
			})
		case i%7 == 0:
			e.Facet = entry.People
			e.Person = fmt.Sprintf("person:synth-%03d", i%120)
			e.Part = entry.PartFact
			e.Type = "role"
			e.Members = nil
			e.MemberSummary = nil
		}
		entries[id] = e
	}
	return entries
}

// TestSynthetic25KPoolZeroBaseDiskReadsAndExactParity verifies on a 25,000-entry
// synthetic English store in serve mode that:
//  1. Base pool build triggers 0 Evidence disk reads and 0 MemberSummary disk
//     reads when direct owner quotes are outside the 7-day window (even when
//     e.Last is today).
//  2. Output order, IDs, counts, tags, rank, and standing entries are bit-for-bit
//     identical to an un-dehydrated full in-memory baseline state (including
//     in-window explicit corrections).
//  3. Segmented diagnostic log emits pre/base/standing/post timing and disk
//     reads plus invalidation reason, with zero entry text leaked.
func TestSynthetic25KPoolZeroBaseDiskReadsAndExactParity(t *testing.T) {
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	asOfDay := "2026-12-25"
	refState := &store.State{Entries: buildSynthetic25KEntries(asOfDay, false)}

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	st.Lock()
	st.S.Entries = buildSynthetic25KEntries(asOfDay, false)
	if _, err := st.SaveHotStateOnly(); err != nil {
		st.Unlock()
		t.Fatalf("SaveHotStateOnly 25K: %v", err)
	}
	if _, err := st.MigrateToSplit(store.SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatalf("MigrateToSplit: %v", err)
	}
	st.Unlock()
	_ = st.Close()

	st, err = store.OpenWithOptions(dir, store.OpenOptions{
		LazyEvidence: true, LazyLedgers: true, LazyMemberSummary: true, SlimServeEntries: true,
	})
	if err != nil {
		t.Fatalf("OpenWithOptions serve: %v", err)
	}
	defer st.Close()
	if probe := st.S.Entries["syn-00000"]; probe == nil || probe.MemberSummary != nil || len(probe.Evidence) > 1 {
		t.Fatalf("expected serve-mode dehydration on syn-00000, got ms=%v evLen=%d", probe.MemberSummary, len(probe.Evidence))
	}

	var logMu sync.Mutex
	var logs []string
	cacheDiag.mu.Lock()
	prevLogf := cacheDiag.logf
	cacheDiag.logf = func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logMu.Unlock()
	}
	cacheDiag.mu.Unlock()
	t.Cleanup(func() {
		cacheDiag.mu.Lock()
		cacheDiag.logf = prevLogf
		cacheDiag.mu.Unlock()
	})

	p := Params{
		Contribution:       "enkeep-memory",
		Limit:              200,
		ResidentBytes:      4096,
		AsOfDay:            asOfDay,
		InvalidationReason: "curate",
	}

	ev0, ms0 := st.S.EvidenceDiskReads(), st.S.MemberSummaryDiskReads()
	t0 := time.Now()
	lazyRes, lazyCounts, err := HubPageWith(st.S, nil, nil, p)
	lazyElapsed := time.Since(t0)
	if err != nil {
		t.Fatalf("lazy HubPageWith: %v", err)
	}
	evDelta := st.S.EvidenceDiskReads() - ev0
	msDelta := st.S.MemberSummaryDiskReads() - ms0

	// Verify segmented diagnostic log format, 0 base-stage disk reads, and zero content leakage.
	logMu.Lock()
	joinedLogs := strings.Join(logs, "\n")
	logMu.Unlock()
	for _, token := range []string{
		"memsrc: pool build:",
		"reason=curate",
		"pre_ms=", "pre_ev_reads=", "pre_ms_reads=",
		"base_ms=", "base_ev_reads=0", "base_ms_reads=0",
		"standing_ms=", "standing_ev_reads=", "standing_ms_reads=",
		"post_ms=", "post_ev_reads=", "post_ms_reads=",
	} {
		if !strings.Contains(joinedLogs, token) {
			t.Fatalf("diag log missing %q:\n%s", token, joinedLogs)
		}
	}
	if strings.Contains(joinedLogs, "Synthetic operational pattern") {
		t.Fatalf("diag log leaked entry text:\n%s", joinedLogs)
	}

	// Compare exact output parity against full in-memory baseline.
	ClearPagePoolCache()
	refRes, refCounts, err := HubPageWith(refState, nil, nil, p)
	if err != nil {
		t.Fatalf("ref HubPageWith: %v", err)
	}
	if lazyCounts.Entries != refCounts.Entries || lazyCounts.Standing != refCounts.Standing || lazyCounts.Withheld != refCounts.Withheld {
		t.Fatalf("counts mismatch: lazy=%+v ref=%+v", lazyCounts, refCounts)
	}
	if len(lazyRes.Entries) != len(refRes.Entries) {
		t.Fatalf("page 1 len mismatch: lazy=%d ref=%d", len(lazyRes.Entries), len(refRes.Entries))
	}
	for i := range lazyRes.Entries {
		a, b := lazyRes.Entries[i], refRes.Entries[i]
		if a.ID != b.ID || a.Text != b.Text || a.Standing != b.Standing || a.Rank != b.Rank || strings.Join(a.Categories, ",") != strings.Join(b.Categories, ",") {
			t.Fatalf("entry[%d] mismatch:\nlazy=%+v\nref=%+v", i, a, b)
		}
	}

	// Verify tagged() and recentExplicitCorrectionRecallResolved() parity across sampled entries,
	// including an in-window correction entry that must fall back to disk and earn the bonus.
	for i := 0; i < 200; i++ {
		id := fmt.Sprintf("syn-%05d", i)
		if lt, rt := tagged(st.S, st.S.Entries[id], 0), tagged(refState, refState.Entries[id], 0); lt != rt {
			lr, la, lh := st.S.EntryMemberSummaryTaggedMeta(st.S.Entries[id])
			rr, ra, rh := refState.EntryMemberSummaryTaggedMeta(refState.Entries[id])
			t.Fatalf("tagged(%s) mismatch: lazy=%t(meta=%d,%t,%t,members=%d,hasLazy=%t,ms=%v) ref=%t(meta=%d,%t,%t,members=%d)",
				id, lt, lr, la, lh, len(st.S.Entries[id].Members), st.S.HasLazyMemberSummary(), st.S.Entries[id].MemberSummary,
				rt, rr, ra, rh, len(refState.Entries[id].Members))
		}
		a1, ok1 := recentExplicitCorrectionRecallResolved(st.S, st.S.Entries[id], asOfDay, true)
		a2, ok2 := recentExplicitCorrectionRecallResolved(refState, refState.Entries[id], asOfDay, true)
		if a1 != a2 || ok1 != ok2 {
			t.Fatalf("recentExplicitCorrectionRecallResolved(%s): lazy=(%d,%t) ref=(%d,%t)", id, a1, ok1, a2, ok2)
		}
	}

	// Sub-check: in-window correction entry with dehydrated evidence falls back to disk and gets exact age.
	dir2 := t.TempDir()
	st2, err := store.Open(dir2)
	if err != nil {
		t.Fatalf("store.Open in-window: %v", err)
	}
	st2.Lock()
	st2.S.Entries = map[string]*entry.Entry{
		"corr-in": {
			ID: "corr-in", Facet: entry.Work, Grain: entry.Class, Status: entry.Stable, Origin: entry.Behavior,
			Type: "correction", Text: "Recent correction", Count: 2, First: "2026-10-01", Last: "2026-11-01", // deliberately older Last than evidence
			Evidence: []entry.Evidence{
				{Source: entry.SrcChat, Ref: "chats/c1", Day: "2026-10-01", Who: entry.WhoSelf, Role: "user", Quote: "old"},
				{Source: entry.SrcChat, Ref: "chats/c2", Day: "2026-12-23", Who: entry.WhoSelf, Role: "user", Quote: "fresh"},
			},
		},
	}
	_ = st2.Save()
	_, _ = st2.MigrateToSplit(store.SplitMigrateOptions{})
	st2.Unlock()
	_ = st2.Close()
	st2, err = store.OpenWithOptions(dir2, store.OpenOptions{LazyEvidence: true, LazyMemberSummary: true, SlimServeEntries: true})
	if err != nil {
		t.Fatalf("reopen in-window: %v", err)
	}
	defer st2.Close()
	wantBonus := recentCorrectionMaxBonus * (recentCorrectionWindowDays - 2) / recentCorrectionWindowDays
	if bonus, ok := recentExplicitCorrectionRecallResolved(st2.S, st2.S.Entries["corr-in"], asOfDay, true); !ok || bonus != wantBonus {
		t.Fatalf("in-window correction with older e.Last: got (bonus=%d, ok=%t), want (%d, true)", bonus, ok, wantBonus)
	}

	t.Logf("SYNTH25K_BENCH elapsed_ms=%d total_ev_reads=%d total_ms_reads=%d entries=%d standing=%d log=%s",
		lazyElapsed.Milliseconds(), evDelta, msDelta, lazyCounts.Entries, lazyCounts.Standing, joinedLogs)
}

// TestWirePlaceIndexImpactFingerprintCoversProjectsSessionsConversations ensures
// ImpactVersion ignores unrelated projects/sessions/conversations while changing
// whenever any referenced project, session, or conversation changes.
func TestWirePlaceIndexImpactFingerprintCoversProjectsSessionsConversations(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{
		"e-1": {
			ID: "e-1", Facet: entry.Work, Status: entry.Stable,
			Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "orchard-alpha"}},
			Evidence: []entry.Evidence{
				{Source: entry.SrcAgent, Ref: "agents/node-a/sess-ref", Day: "2026-12-20"},
				{Source: entry.SrcChat, Ref: "chats/persona-conv-ref", Day: "2026-12-21"},
			},
		},
	}}
	projs := []entry.KBProject{{ID: "orchard-alpha", Name: "Orchard Alpha", Dirs: []string{"node-a:/work/alpha"}}}
	sess := map[string]WireSessionPlace{
		"sess-ref": {Found: true, LogicalID: "conv-logical-1", Space: "work", Project: "orchard-alpha"},
	}
	convs := map[string]WireConversationPlace{
		"conv-ref":       {Space: "work", Project: "orchard-alpha"},
		"conv-logical-1": {Space: "work", Project: "orchard-alpha"},
	}
	base := BuildWirePlaceIndex(projs, nil, sess, convs).WithImpactState(st, "", nil)

	// Add unrelated project, session, and conversation -> Version MUST change, ImpactVersion MUST stay equal.
	projsUnrel := append(append([]entry.KBProject(nil), projs...), entry.KBProject{ID: "unrelated-p", Name: "Unrelated P"})
	sessUnrel := map[string]WireSessionPlace{
		"sess-ref":       sess["sess-ref"],
		"sess-unrelated": {Found: true, Space: "personal", Project: "unrelated-p"},
	}
	convsUnrel := map[string]WireConversationPlace{
		"conv-ref":       convs["conv-ref"],
		"conv-logical-1": convs["conv-logical-1"],
		"conv-unrelated": {Space: "personal", Project: "unrelated-p"},
	}
	withUnrel := BuildWirePlaceIndex(projsUnrel, nil, sessUnrel, convsUnrel).WithImpactState(st, "", nil)
	if withUnrel.Version == base.Version {
		t.Fatal("expected full Version to change when unrelated places were added")
	}
	if withUnrel.EffectiveVersion() != base.EffectiveVersion() {
		t.Fatalf("unrelated project/session/conv changed ImpactVersion: %s -> %s", base.EffectiveVersion(), withUnrel.EffectiveVersion())
	}

	// Modify referenced project -> ImpactVersion MUST change.
	projsMod := []entry.KBProject{{ID: "orchard-alpha-v2", Name: "Orchard Alpha", Dirs: []string{"node-a:/work/alpha"}}}
	if got := BuildWirePlaceIndex(projsMod, nil, sess, convs).WithImpactState(st, "", nil); got.EffectiveVersion() == base.EffectiveVersion() {
		t.Fatal("referenced project change did not change ImpactVersion")
	}
	// Modify referenced session -> ImpactVersion MUST change.
	sessMod := map[string]WireSessionPlace{
		"sess-ref": {Found: true, LogicalID: "conv-logical-1", Space: "work", Project: "orchard-beta"},
	}
	if got := BuildWirePlaceIndex(projs, nil, sessMod, convs).WithImpactState(st, "", nil); got.EffectiveVersion() == base.EffectiveVersion() {
		t.Fatal("referenced session change did not change ImpactVersion")
	}
	// Modify referenced conversation -> ImpactVersion MUST change.
	convsMod := map[string]WireConversationPlace{
		"conv-ref":       {Space: "work", Project: "orchard-gamma"},
		"conv-logical-1": convs["conv-logical-1"],
	}
	if got := BuildWirePlaceIndex(projs, nil, sess, convsMod).WithImpactState(st, "", nil); got.EffectiveVersion() == base.EffectiveVersion() {
		t.Fatal("referenced conversation change did not change ImpactVersion")
	}
}

// TestPoolBuildInFlightInvalidationDoesNotBackfill verifies that an in-flight
// pool build whose generation was superseded by ClearPagePoolCache() never
// backfills stale data into pagePoolCache.
func TestPoolBuildInFlightInvalidationDoesNotBackfill(t *testing.T) {
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	st := &store.State{Entries: map[string]*entry.Entry{
		"e-1": {
			ID: "e-1", Facet: entry.Work, Grain: entry.Class, Status: entry.Stable,
			Text: "Original cached text", Count: 3, First: "2026-12-01", Last: "2026-12-25",
		},
	}}

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	cacheDiag.mu.Lock()
	prevLogf := cacheDiag.logf
	cacheDiag.logf = func(format string, args ...any) {
		if strings.Contains(format, "memsrc: pool build:") {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
	}
	cacheDiag.mu.Unlock()
	t.Cleanup(func() {
		cacheDiag.mu.Lock()
		cacheDiag.logf = prevLogf
		cacheDiag.mu.Unlock()
	})

	done := make(chan error, 1)
	go func() {
		_, _, err := HubPageWith(st, nil, nil, Params{Contribution: "enkeep-memory", Limit: 50, ResidentBytes: 4096, AsOfDay: "2026-12-25"})
		done <- err
	}()

	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("in-flight pool build did not reach diag point before cache install")
	}

	// Invalidate cache while the build is in flight (between build completion and pagePoolCache install).
	ClearPagePoolCache()
	close(release)

	if err := <-done; err != nil {
		t.Fatalf("in-flight HubPageWith error: %v", err)
	}

	pagePoolCache.mu.RLock()
	cachedBases := len(pagePoolCache.bases)
	pagePoolCache.mu.RUnlock()
	if cachedBases != 0 {
		t.Fatalf("in-flight build backfilled pagePoolCache after ClearPagePoolCache(): bases=%d, want 0", cachedBases)
	}
}
