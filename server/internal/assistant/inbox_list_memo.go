package assistant

import (
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
)

// inboxMemoVerify is set by the package's tests (TestMain): every list also encodes each kept item again and notes a
// difference (inboxMemoStale), so a change of an item that forgets nothing (touched, ChainAdd, saveInboxPrepared)
// fails the run.
var inboxMemoVerify bool

// inboxListing is the list of all (or not) as the bytes of an answer.
func inboxListing(all bool) ledger.Listing {
	if inboxMemoVerify {
		return ledger.NewListing(all).Verifying(&inboxMemoStale)
	}
	return ledger.NewListing(all)
}

// Tests check memoized rows against fresh encodings even when the whole list hits.
var inboxMemoStale inboxview.Verification
