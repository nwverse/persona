package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Release is the node-free idle-release decision shape: when the process may
// be let go and the token threshold that triggers a compaction first.
type Release struct {
	After     time.Duration
	CompactAt int
}

// ReleaseFromPolicy parses the manager's idle-compaction release fields with
// the shared range rules. A value outside its range is left at zero, exactly
// as when the manager did not send it.
func ReleaseFromPolicy(c assistantwire.IdleCompaction) Release {
	var r Release
	if assistantwire.ReleaseMinutesValid(c.ReleaseMinutes) {
		r.After = time.Duration(c.ReleaseMinutes) * time.Minute
	}
	if assistantwire.ReleaseTokensValid(c.ReleaseTokens) {
		r.CompactAt = c.ReleaseTokens
	}
	return r
}

// ReapAfter reports whether idle has passed the release window. A zero After
// means the caller keeps its own default timeout and this rule does not move.
func (r Release) ReapAfter(idle time.Duration) bool {
	return r.After > 0 && idle > r.After
}

// Compactable reports whether a Claude-style process with contextTokens is at
// or above the release token threshold. A zero threshold never qualifies.
func (r Release) Compactable(contextTokens int) bool {
	return r.CompactAt > 0 && contextTokens >= r.CompactAt
}
