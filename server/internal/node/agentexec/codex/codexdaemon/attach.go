package codexdaemon

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/proto"
)

type Claims interface {
	CodexClaims() func(proto.CodexServer) string
}

// AttachServers keeps a connection to each of servers that no runtime claims and none to one a
// runtime does. servers is the whole inventory: an instance that left it is no longer noted as claimed, and is logged
// as claimed again if it comes back while a runtime still claims it.
func (n *Registry) AttachServers(ctx context.Context, servers []proto.CodexServer) {
	r := n
	if r == nil {
		return
	}
	r.attach.Lock()
	defer r.attach.Unlock()
	claimant := n.claims.CodexClaims()
	for _, s := range servers {
		if by := claimant(s); by != "" {
			n.leaveClaimed(s, by)
			continue
		}
		n.claimEnded(s)
		n.ensureRemote(ctx, s)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for id := range r.claimed {
		if !slices.ContainsFunc(servers, func(s proto.CodexServer) bool { return s.ID == id }) {
			delete(r.claimed, id)
		}
	}
}

// ReleaseClaimed closes the connections to the instances a runtime claims now, as the next discovery round would, up
// to 5 s later: a runtime just said hello with claims, and from its answer on the node calls nothing on them. The
// instances it has no connection to are left to that round.
func (n *Registry) ReleaseClaimed() {
	r := n
	if r == nil {
		return
	}
	r.attach.Lock()
	defer r.attach.Unlock()
	claimant := n.claims.CodexClaims()

	r.mu.Lock()
	connected := make([]proto.CodexServer, 0, len(r.remotes))
	for _, c := range r.remotes {
		connected = append(connected, c.spec)
	}
	r.mu.Unlock()
	for _, s := range connected {
		if by := claimant(s); by != "" {
			n.leaveClaimed(s, by)
		}
	}
}
