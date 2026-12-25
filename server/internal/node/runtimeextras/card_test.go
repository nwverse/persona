package runtimeextras

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A card under an id of the runtime's own keeps the time the runtime gives, so that asked again it is the same card; a
// card to read stays a day; the seconds a runtime gives only shorten its life.
func TestStampCard(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	const hook = 30 * time.Minute
	asked := now.Add(-3 * time.Hour)
	for _, tc := range []struct {
		name       string
		ix         proto.Interaction
		ownID      bool
		seconds    int
		created    time.Time
		staysUntil time.Time
	}{
		{"no time given", proto.Interaction{}, true, 0, now, now.Add(hook)},
		{"its own id and time", proto.Interaction{CreatedAt: asked}, true, 0, asked, now.Add(hook)},
		{"a time without an id of its own", proto.Interaction{CreatedAt: asked}, false, 0, now, now.Add(hook)},
		{"a time to come", proto.Interaction{CreatedAt: now.Add(time.Minute)}, true, 0, now, now.Add(hook)},
		{"to read", proto.Interaction{CreatedAt: asked, TerminalOnly: true}, true, 0, asked, now.Add(24 * time.Hour)},
		{"shorter", proto.Interaction{}, true, 60, now, now.Add(time.Minute)},
		{"to read, shorter", proto.Interaction{TerminalOnly: true}, true, 7200, now, now.Add(2 * time.Hour)},
		{"never longer", proto.Interaction{}, true, 7200, now, now.Add(hook)},
	} {
		ix := tc.ix
		StampCard(&ix, tc.ownID, now, hook, tc.seconds)
		if !ix.CreatedAt.Equal(tc.created) || !ix.ExpiresAt.Equal(tc.staysUntil) {
			t.Errorf("%s: %s until %s, want %s until %s", tc.name, ix.CreatedAt, ix.ExpiresAt, tc.created, tc.staysUntil)
		}
	}
}
