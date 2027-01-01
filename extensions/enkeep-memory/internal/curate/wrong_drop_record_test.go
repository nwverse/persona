package curate

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func wrongDropFixture(t *testing.T) (*Curator, *entry.Entry, entry.Evidence, entry.Evidence) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st.S.WrongLineages = []entry.LineageTombstone{{
		LedgerRef: "lr-synthetic", EvidenceIDs: []string{"i-wrong"}, MarkedAt: "2027-01-02",
	}}
	c := &Curator{St: st, Cfg: Defaults(), Loc: time.UTC, Now: func() time.Time {
		return time.Date(2027, 1, 3, 4, 0, 0, 0, time.UTC)
	}}
	owner := entry.Evidence{
		Source: entry.SrcAgent, Ref: "agents/synthetic/direct", Day: "2027-01-01", N: 7,
		Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement,
		SessionClass: entry.SessionDirectHuman, Quote: "synthetic direct statement",
	}
	unverified := owner
	unverified.Ref = "agents/synthetic/unverified"
	unverified.N = 8
	unverified.Who = ""
	unverified.Authority = ""
	unverified.SessionClass = ""
	unverified.Speaker = norm.UnverifiedSpeaker
	e := &entry.Entry{ID: "i-wrong", Facet: entry.World, Text: "synthetic blocked claim", Evidence: []entry.Evidence{owner, unverified}}
	return c, e, owner, unverified
}

func TestWrongLineageBlockRecordsEachEvidenceOnce(t *testing.T) {
	c, e, _, _ := wrongDropFixture(t)
	if !c.wrongLineageBlocks(e, e.ID, true) {
		t.Fatal("control call was not blocked")
	}
	if len(c.St.S.Rejections) != 0 {
		t.Fatal("call without a drop source must not record a write drop")
	}
	if !c.wrongLineageBlocks(e, e.ID, true, e) {
		t.Fatal("recording wrapper changed the block result")
	}
	rows := c.St.S.Rejections
	if len(rows) != 2 {
		t.Fatalf("rejections=%d, want one per evidence row", len(rows))
	}
	owners := 0
	for _, r := range rows {
		if r.Code != store.RejectionWrongLineageBlock || r.Claim != "" {
			t.Fatalf("unexpected rejection: %+v", r)
		}
		if r.BlockedBy != "lr-synthetic" || r.MarkedAt != "2027-01-02" || r.Day != "2027-01-03" {
			t.Fatalf("missing drop/tombstone metadata: %+v", r)
		}
		if !strings.Contains(r.Source, "i-wrong|agents/synthetic/") {
			t.Fatalf("source lacks entry and evidence coordinates: %q", r.Source)
		}
		if r.Owner {
			owners++
			if r.EvidenceDay != "2027-01-01" || r.EvidenceDay >= r.MarkedAt {
				t.Fatalf("owner evidence date does not distinguish pre-mark evidence: %+v", r)
			}
		}
	}
	if owners != 1 {
		t.Fatalf("owner rows=%d, want exactly one verified owner row", owners)
	}
	c.wrongLineageBlocks(e, e.ID, true, e)
	if len(c.St.S.Rejections) != 2 {
		t.Fatalf("reread duplicated rows: %d", len(c.St.S.Rejections))
	}
	e.Evidence = append(e.Evidence, entry.Evidence{
		Source: entry.SrcAgent, Ref: "agents/synthetic/direct", Day: "2027-01-01", N: 9,
		Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement,
		SessionClass: entry.SessionDirectHuman, Quote: "another synthetic statement",
	})
	c.wrongLineageBlocks(e, e.ID, true, e)
	if len(c.St.S.Rejections) != 3 {
		t.Fatalf("new evidence coordinate did not produce its own row: %d", len(c.St.S.Rejections))
	}
}

func TestFastPendingTombstoneRecordsSameDrop(t *testing.T) {
	c, e, _, _ := wrongDropFixture(t)
	ts := c.St.S.WrongLineages[0]
	if c.applyLiveDeltaFastObserveLocked(store.LiveDeltaEvent{Entry: e}, []entry.LineageTombstone{ts}) {
		t.Fatal("fast observation was applied despite the pending tombstone")
	}
	if len(c.St.S.Rejections) != 2 {
		t.Fatalf("rejections=%d, want both evidence rows", len(c.St.S.Rejections))
	}
}

func TestObserveWrongLineageDropRecordsAtEntryGate(t *testing.T) {
	c, _, owner, _ := wrongDropFixture(t)
	e := &entry.Entry{ID: "i-wrong", Facet: entry.World, Grain: entry.Action, Text: "synthetic blocked claim", Evidence: []entry.Evidence{owner}}
	c.St.Lock()
	got := c.Observe(e, "test-run")
	c.St.Unlock()
	if got != "" {
		t.Fatalf("Observe id=%q, want the same empty result as main", got)
	}
	if len(c.St.S.Rejections) != 1 || !c.St.S.Rejections[0].Owner {
		t.Fatalf("entry gate did not record the verified drop: %+v", c.St.S.Rejections)
	}
}

func TestWrongLineageDropRecordsLazyEvidenceCoordinates(t *testing.T) {
	_, eagerE, _, _ := wrongDropFixture(t)
	_, lazy := openDualLazyCurateStores(t, []*entry.Entry{eagerE})
	stored := lazy.S.Entries[eagerE.ID]
	if !lazy.S.IsEvidenceLazy(stored) {
		t.Fatal("fixture did not externalize the candidate evidence")
	}
	lazy.S.WrongLineages = []entry.LineageTombstone{{LedgerRef: "lr-synthetic", EvidenceIDs: []string{eagerE.ID}, MarkedAt: "2027-01-02"}}
	c := &Curator{St: lazy, Cfg: Defaults(), Loc: time.UTC, Now: func() time.Time {
		return time.Date(2027, 1, 3, 4, 0, 0, 0, time.UTC)
	}}
	if !c.wrongLineageBlocks(stored, stored.ID, true, stored) {
		t.Fatal("blocked lazy-evidence candidate was not refused")
	}
	rows := lazy.S.Rejections
	if len(rows) != 2 {
		t.Fatalf("rejections=%d, want both externalized evidence rows", len(rows))
	}
	for _, n := range []string{"#7#0", "#8#0"} {
		found := false
		for _, r := range rows {
			found = found || strings.Contains(r.Source, n)
		}
		if !found {
			t.Fatalf("missing evidence coordinate %s in %+v", n, rows)
		}
	}
}

func TestDailyReportShowsWrongDropCountsOnlyWhenPresent(t *testing.T) {
	c, e, _, _ := wrongDropFixture(t)
	c.wrongLineageBlocks(e, e.ID, true, e)
	run := &store.Run{Counts: map[string]int{}}
	// Both evidence days precede this report day; the cumulative line still counts them.
	report := c.dailyReport("2027-01-05", run, store.Funnel{})
	if !strings.Contains(report, "旧标错拦截：累计 2 条证据，其中核实本人原话 1 条") {
		t.Fatalf("report lacks wrong-drop counts:\n%s", report)
	}
	c.St.S.Rejections = nil
	if report := c.dailyReport("2027-01-05", run, store.Funnel{}); strings.Contains(report, "旧标错拦截") {
		t.Fatal("zero wrong drops must keep the report line hidden")
	}
}
