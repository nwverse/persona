package compactbeforeinput

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Release is when a managed assistant conversation's idle process is let go and the context it is compacted at
// first, from the manager's idle compaction policy (assistant.idle_release_minutes, a saved
// assistant.idle_auto_compact_tokens, #12008). Zero values keep the node's own 20-minute rule and the window's
// threshold.
type Release struct {
	After     time.Duration
	CompactAt int
}

// ReleaseOf reads a policy's release fields; one out of range is left at zero, as if it were not sent.
func ReleaseOf(c assistantwire.IdleCompaction) Release {
	var r Release
	if assistantwire.ReleaseMinutesValid(c.ReleaseMinutes) {
		r.After = time.Duration(c.ReleaseMinutes) * time.Minute
	}
	if assistantwire.ReleaseTokensValid(c.ReleaseTokens) {
		r.CompactAt = c.ReleaseTokens
	}
	return r
}
