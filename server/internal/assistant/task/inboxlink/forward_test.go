package inboxlink

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger/ledgertest"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
)

// A CI failure filed from a pull request's status is delivered by the claim on that status. Forwarding it as well would
// tell the Agent twice; a connector's own notification still goes.
func TestForwardsLeaveClaimedCIFailures(t *testing.T) {
	book := ledger.New(nil, nil, nil, nil, nil, nil, nil)
	for _, it := range []*record.InboxItem{
		{ID: "claimed", Kind: "ci_failed", Last: "pr-ci:1"},
		{ID: "notified", Kind: "ci_failed", Last: "2026-01-02T03:04:05Z"},
	} {
		ledgertest.Look(book).Items()[it.ID] = it
	}
	got := NewLinker(book).Forwards(func(*record.InboxItem, []string) bool { return true })
	if len(got) != 1 || got[0].Item().ID != "notified" {
		t.Fatalf("%d items go to the task, want the connector's notification alone", len(got))
	}
}
