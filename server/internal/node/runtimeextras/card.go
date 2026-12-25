package runtimeextras

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// readCardLife is how long a card to read stays (proto.Interaction.TerminalOnly): nobody waits on it with a call, it
// says what another app asks until it was answered there.
const readCardLife = 24 * time.Hour

// StampCard gives ix, a card a runtime asks at now, its time and its end: after hookTimeout, or readCardLife for a card
// to read; seconds, when the runtime gives them, only shorten it. The time is now, but for a card under an id of the
// runtime's own (ownID) the one the runtime gives: the hub tells one card from another by its id and its time, so a
// runtime that asks again after the hub or the node was away gets the card it had, not a refusal.
func StampCard(ix *proto.Interaction, ownID bool, now time.Time, hookTimeout time.Duration, seconds int) {
	if !ownID || ix.CreatedAt.IsZero() || ix.CreatedAt.After(now) {
		ix.CreatedAt = now
	}
	life := hookTimeout
	if ix.TerminalOnly {
		life = readCardLife
	}
	if given := time.Duration(seconds) * time.Second; given > 0 && given < life {
		life = given
	}
	ix.ExpiresAt = now.Add(life)
}
