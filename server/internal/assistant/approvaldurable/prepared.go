// Persona: layer application

package approvaldurable

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
)

// randomHex is the same random-byte/hex encoding the root used for run ids.
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// UpdateExpiry persists a clarification expiry on the durable prepared row and
// the card book. A card without a saved durable expiry is a no-op.
func UpdateExpiry(p ClarifyPort, ctx context.Context, card *cardbook.Card, deadline time.Time) error {
	ix, d, ok := p.Cards().SavedExpiry(card)
	if !ok {
		return nil
	}
	updated, err := p.Durable().SaveExpiry(ctx, ix, d, deadline)
	if updated != nil && err == nil {
		p.Cards().ExpirySaved(card, updated)
	}
	return err
}

// Windows builds the approval timing windows from the port's dynamic durations.
// Expiry callbacks run only while the manager run is alive; refresh shows a card
// only when the book accepted the refreshed window.
func Windows(p ResolvePort, first, stale time.Duration) cardbook.Windows {
	runCtx := p.RunCtx()
	var w cardbook.Windows
	w = cardbook.NewWindows(first, p.WaitingWindow(), p.PauseBudget(), stale,
		func(card *cardbook.Card, gen uint64) {
			if runCtx.Err() == nil {
				ClarifyFlow{}.WaitOver(p, card, gen)
			}
		},
		func(card *cardbook.Card) {
			ClarifyFlow{}.PausedTooLong(p, card)
		},
		func(card *cardbook.Card) {
			if ix, ok := p.Cards().Refresh(card, w); ok {
				p.ShowCard(ix)
			}
		},
	)
	return w
}
