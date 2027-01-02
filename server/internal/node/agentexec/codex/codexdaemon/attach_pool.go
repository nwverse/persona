package codexdaemon

import (
	"github.com/nwverse/persona/server/internal/proto"
)

// leaveClaimedCodex: runtime by claims instance s. Its connection, if there is one, closes, and its threads leave the
// list with it as when the app-server goes away; its backoff is forgotten, so it is dialled at once when the claim
// ends. Callers hold codices.attach.
func (n *Registry) leaveClaimed(s proto.CodexServer, by string) {
	r := n
	r.mu.Lock()
	c := r.remotes[s.ID]
	if c != nil {
		c.queues.Retire()
	}
	delete(r.remotes, s.ID) // c's run no longer counts its end as a failed attempt (backoff.go)
	r.retryBook.Forget(s.ID)
	was := r.claimed[s.ID]
	if r.claimed == nil {
		r.claimed = map[string]string{}
	}
	r.claimed[s.ID] = by
	r.mu.Unlock()
	if c != nil {
		c.close()
	}
	if was != by {
		n.logf("codex %s: runtime %s serves it and claims it (codex_claims); not attaching while the claim holds", s.ID, by)
	}
}

// codexClaimEnded: no runtime claims instance s now; the log says so if one did. Callers hold codices.attach.
func (n *Registry) claimEnded(s proto.CodexServer) {
	r := n
	r.mu.Lock()
	by, was := r.claimed[s.ID]
	delete(r.claimed, s.ID)
	r.mu.Unlock()
	if was {
		n.logf("codex %s: runtime %s no longer claims it; attaching again", s.ID, by)
	}
}
