package store

import (
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestRestatementStableKeyWithoutEvidenceIDs(t *testing.T) {
	ts := entry.LineageTombstone{LedgerRef: "lr-stable", TextFingerprint: "fingerprint", MarkedAt: "2026-12-31T00:00:00Z"}
	key := LineageStableKey(ts)
	if key != "lr-stable" {
		t.Fatalf("key=%q want ledger ref", key)
	}
	e := &entry.Entry{ID: "i-new", Facet: entry.Interaction, Grain: entry.Action, LedgerRef: "lr-stable",
		Evidence: []entry.Evidence{{Day: "2027-01-01", Ref: "chats/x", N: 1, Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Quote: "later statement"}}}
	d1 := CheckOwnerRestatement(&State{}, e, e.ID, []entry.LineageTombstone{ts}, time.UTC)
	d2 := CheckOwnerRestatement(&State{}, e, e.ID, []entry.LineageTombstone{ts}, time.UTC)
	if d1.Blocked || d1.NewID == "" || d1.NewID != d2.NewID {
		t.Fatalf("decisions blocked=%v ids=%q/%q", d1.Blocked, d1.NewID, d2.NewID)
	}
}

func TestLatestTombstoneOrderIndependentAndUnionsIDs(t *testing.T) {
	at := "2026-12-31T00:00:00Z"
	eventTS := entry.LineageTombstone{MarkedAt: at, EvidenceIDs: []string{"i-a", "i-b"}, TextFingerprint: "fp"}
	targetTS := entry.LineageTombstone{MarkedAt: at, EvidenceIDs: []string{"i-a"}, TextFingerprint: "fp", NearScope: "scope"}
	orders := [][]entry.LineageTombstone{{eventTS, targetTS}, {targetTS, eventTS}}
	var first string
	for i, order := range orders {
		latest, ok := latestTombstone(order, time.UTC)
		if !ok {
			t.Fatal("missing latest")
		}
		id := RestatementID(LineageStableKey(latest), latest.MarkedAt, "action")
		if i == 0 {
			first = id
		} else if id != first {
			t.Fatalf("order changed ID: %q != %q", id, first)
		}
	}
}
