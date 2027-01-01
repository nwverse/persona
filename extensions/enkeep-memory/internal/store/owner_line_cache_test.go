package store

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestAutomatedSummaryLeafUsesStoredEvidenceClass(t *testing.T) {
	ev := entry.Evidence{
		Source: entry.SrcAgent, Ref: "agents/host-a/ses-dispatch", Day: "2026-12-02",
		Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, QuoteRef: "qr-owner",
	}
	st := &State{
		SeenSessions: map[string]*SeenSession{
			"host-a/ses-dispatch": {SessionClass: entry.SessionDispatchedTask},
		},
		Entries: map[string]*entry.Entry{"leaf-owner": {ID: "leaf-owner", Evidence: []entry.Evidence{ev}}},
	}
	cold := st.NewColdEntryBatchLookup()
	defer cold.Close()
	lf := entry.MemberLeafEvent{LeafID: "leaf-owner", Ref: ev.Ref, Day: ev.Day, QuoteRef: ev.QuoteRef}
	if isAutomatedSummaryLeaf(st, cold, lf) {
		t.Fatal("a stored owner row must not be deleted merely for its ordinary dispatched hint")
	}
	st.SeenSessions["host-a/ses-dispatch"].SessionClass = entry.SessionScheduled
	if !isAutomatedSummaryLeaf(st, cold, lf) {
		t.Fatal("scheduled whole-session hint must still remove the leaf")
	}
	st.SeenSessions["host-a/ses-dispatch"].SessionClass = entry.SessionDispatchedTask
	lf.LeafID = "missing-leaf"
	if !isAutomatedSummaryLeaf(st, cold, lf) {
		t.Fatal("missing full evidence must fail closed instead of promoting the ref-level hint")
	}
}
