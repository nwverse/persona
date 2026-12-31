package store

import (
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestCheckRestatementWithoutEvidenceIDsOnLaterDay(t *testing.T) {
	ts := entry.LineageTombstone{LedgerRef: "lr-stable", TextFingerprint: "fingerprint", MarkedAt: "2026-12-31T00:00:00Z"}
	e := &entry.Entry{ID: "i-new", Facet: entry.Interaction, Grain: entry.Action, LedgerRef: "lr-stable",
		Evidence: []entry.Evidence{{Day: "2027-01-01", Ref: "chats/x", N: 1, Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Quote: "later statement"}}}
	now := time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)
	st := &State{WrongLineages: []entry.LineageTombstone{ts}}
	d := CheckOwnerRestatement(st, e, e.ID, now, time.UTC)
	if d.Blocked || d.NewID == "" || d.ReleaseAt == "" || d.ReleaseDay != "2027-01-01" {
		t.Fatalf("decision=%+v", d)
	}
}

func TestReleasedRReadScenarios(t *testing.T) {
	e := &entry.Entry{ID: "i-r", LedgerRef: "lr-old", Text: "synthetic released requirement"}
	entry.SetOwnerRelease(e, "2026-11-01T10:00:00Z", "2026-11-01")
	oldLedger := entry.LineageTombstone{LedgerRef: "lr-old", MarkedAt: "2026-10-31T10:00:00Z"}
	if IsCurrentLineageBlocked(e, e.ID, []entry.LineageTombstone{oldLedger}) {
		t.Fatal("released R with old ledger ref became blocked after 30 days")
	}
	laterText := entry.LineageTombstone{TextFingerprint: e.Text, MarkedAt: "2026-12-03T10:00:00Z"}
	if !IsCurrentLineageBlocked(e, e.ID, []entry.LineageTombstone{laterText}) {
		t.Fatal("later same-text mark did not block released R")
	}
}

func TestTombstoneMarkDayUsesOwnerLocationAcrossMidnight(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Skipf("location unavailable: %v", err)
	}
	ts := entry.LineageTombstone{MarkedAt: "2026-12-30T18:00:00Z"}
	if got, ok := tombstoneMarkDay(ts, loc); !ok || got != "2026-12-31" {
		t.Fatalf("owner day=%q ok=%v, want 2026-12-31", got, ok)
	}
	if got, ok := tombstoneMarkDay(ts, time.UTC); !ok || got != "2026-12-30" {
		t.Fatalf("UTC day=%q ok=%v, want 2026-12-30", got, ok)
	}
}

func TestOwnerReleaseCoversOnlyEarlierContentMarks(t *testing.T) {
	release := time.Date(2026, 12, 31, 2, 0, 0, 0, time.UTC)
	e := &entry.Entry{ID: "i-r", LedgerRef: "lr-rule", Text: "synthetic release text"}
	entry.SetOwnerRelease(e, release.Format(time.RFC3339Nano), "2026-12-31")
	earlier := entry.LineageTombstone{LedgerRef: "lr-rule", MarkedAt: "2026-12-31T01:59:59Z"}
	later := entry.LineageTombstone{LedgerRef: "lr-rule", MarkedAt: "2026-12-31T02:00:01Z"}
	dateOnly := entry.LineageTombstone{LedgerRef: "lr-rule", MarkedAt: "2027-01-01"}
	invalid := entry.LineageTombstone{LedgerRef: "lr-rule"}
	if IsCurrentLineageBlocked(e, e.ID, []entry.LineageTombstone{earlier}) {
		t.Fatal("earlier content mark blocked released entry")
	}
	for _, ts := range []entry.LineageTombstone{later, dateOnly, invalid} {
		if !IsCurrentLineageBlocked(e, e.ID, []entry.LineageTombstone{ts}) {
			t.Fatalf("mark should block released entry: %+v", ts)
		}
	}
	identity := entry.LineageTombstone{EvidenceIDs: []string{"i-r"}, MarkedAt: "2026-12-30T00:00:00Z"}
	if !IsCurrentLineageBlocked(e, e.ID, []entry.LineageTombstone{identity}) {
		t.Fatal("identity mark must always block")
	}
}
