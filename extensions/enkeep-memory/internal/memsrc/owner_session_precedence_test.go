package memsrc

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestResidentTwoDayGateStillExcludesAgentDispatch(t *testing.T) {
	ev := func(day, ref string) entry.Evidence {
		return entry.Evidence{
			Source: entry.SrcAgent, Ref: ref, Day: day, N: 1,
			Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection,
			SessionClass: entry.SessionDirectHuman,
			Quote:        "Verify the sender before treating the line as a direct correction.",
		}
	}
	st := &store.State{Entries: map[string]*entry.Entry{
		"e-agent-days": {
			ID: "e-agent-days", Status: entry.Stable,
			Evidence: []entry.Evidence{
				ev("2026-12-02", "agents/host-a/ses-dispatch-1"),
				ev("2026-12-05", "agents/host-a/ses-dispatch-2"),
			},
		},
	}}
	lookup := func(id string) *entry.Entry { return st.Entries[id] }
	for _, ev := range st.Entries["e-agent-days"].Evidence {
		if !entry.IsVerifiedOwnerEvidenceResolved(ev, entry.SessionQuoteHint{}, ev.Quote, true) {
			t.Fatalf("test row should pass the general verified-owner predicate")
		}
	}
	if hasVerifiedDirectOwnerEvidenceDays(st, []string{"e-agent-days"}, lookup, 2) {
		t.Fatal("agent-session rows must not enter the resident-only two-day confirmation")
	}
}
