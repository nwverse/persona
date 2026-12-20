package node

import (
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdaemon"
)

// codexRejectEvery is how long a refused endpoint waits between log lines while its handshakes keep being refused.
const codexRejectEvery = codexdaemon.RejectEvery

// noteRejected records that a handshake to endpoint was refused with status at at, and returns the lines to log:
// the first refusal of an (endpoint, status) at once; then one line on the first refusal at least codexRejectEvery
// after the previous line; on a status change, a flush of the old status's pending count (with its own last_at) and
// the new status's first line. Callers hold r.mu. The transition book lives in codexdaemon.RejectLog.
func (r *codexRegistry) noteRejected(endpoint string, status int, at time.Time) []string {
	return r.rejectLog.NoteRejected(endpoint, status, at)
}

// noteReached forgets endpoint's refusals: its handshake went through. Callers hold r.mu.
func (r *codexRegistry) noteReached(endpoint string) {
	r.rejectLog.NoteReached(endpoint)
}

func codexRejectLine(endpoint string, status, attempts int, lastAt time.Time) string {
	return codexdaemon.RejectLine(endpoint, status, attempts, lastAt)
}
