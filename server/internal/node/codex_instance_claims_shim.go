package node

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexclaims"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A runtime that serves an app-server-compatible daemon's chats itself (a companion that ships with the daemon and
// talks to its app-server like any client) lists those chats as its own sessions. The node attaches to every
// app-server it finds (codex_remote.go), so it would follow the same endpoint a second time: it reads the daemon's
// loaded threads every 5 s and lists those the runtime's rows do not name (codex_thread, runtimecodex.go). So the
// runtime claims the instance in runtime.hello (codex_claims: its Codex home, its endpoint, or both; the feature
// codex_claims): while the claim holds, the node keeps no connection to a matching instance, one it finds later too,
// and calls nothing on it. It is deduplication, not a lock: the daemon still orders the writes of all its clients, and
// every client can still write. The claim stands for codexclaims.Keep after the runtime's last connection left, so a
// runtime that restarts does not have the node attach to the instance, list its threads under the node's own rows and
// drop those again once the runtime is back. The runtime's own rows still leave the list while it is gone: as for any
// runtime, only rows whose conversation is a Claude transcript here stay (runtimeaway.go). A hello without claims ends
// them at once. Only a runtime on this machine's socket claims: a daemon's (daemons.go) app-servers are another
// machine's.
// docs/integrations/runtimes.md ("Claiming a Codex app-server instance (optional)").

// codexClaimsOf is what a runtime claims, when its last live connection left (zero while a live connection holds it),
// and the newest connection serial that updated it.

// heldCodexClaim is a claim that holds now, and the runtime that made it.

// claimCodex records what h's runtime claims with the hello it just said (none: it claims nothing from now on), and has
// the Node serving the hub leave the instances it claims before the hello is answered. A daemon claims nothing.
func runtimewireCodexClaims(claims []runtimewire.CodexClaim) []codexclaims.Claim {
	if len(claims) == 0 {
		return nil
	}
	out := make([]codexclaims.Claim, len(claims))
	for i, c := range claims {
		out[i] = codexclaims.Claim{Home: c.Home, Endpoint: c.Endpoint}
	}
	return out
}

func (rh *RuntimeHost) claimCodex(h *runtimeowner.Conn, claims []codexclaims.Claim) {
	if h.IsDaemon() {
		claims = nil
	}
	claims = codexclaims.Clean(claims)
	if !rh.reg.SetCodexClaims(h, claims) || len(claims) == 0 {
		return
	}
	rh.logger.Printf("runtime %s #%d claims %d Codex app-server instance(s) it serves", h.ID(), h.Serial(), len(claims))
	if n := rh.current(); n != nil {
		n.releaseClaimedCodex()
	}
}

// codexConnLiveLocked reports whether h is still registered, has not been superseded as stale by a newer hello, and
// whose peer has not closed yet. Callers hold b.mu.

// hasLiveCodexConnLocked reports whether runtime id still has any live connection. Callers hold b.mu.

// setCodexClaims replaces what h's runtime claims; none: it claims nothing from now on, with no grace.
// A connection already superseded by a newer hello is ignored so a stale hello cannot overwrite newer claims or clear a
// departed claimant's keep timestamp. Returns false when h was ignored.

// h closed while its hello was being answered (remove ran or peer closed first) and no live connection remains:
// preserve an existing grace timestamp so a dead hello cannot extend or clear it, or start the keep now.

// leftCodexClaims notes that runtime id has no live connection any more: its claims stand for codexclaims.Keep. Callers
// hold b.mu.

// another live connection of the same runtime (it reconnected before the old one was gone)

// heldCodexClaims is every claim that holds now: those of the connected runtimes, and for codexclaims.Keep those of the
// runtimes that left; ordered by runtime, so the same one is named for an instance two of them claim.

// resolveCodexClaims is held resolved as the node resolves its instances: a home absolute with its links followed
// (canonicalCodexHome), an endpoint as codexclaims.CanonicalEndpoint has it. A claim with a part that resolves to nothing
// names no instance and is left out.
func (n *Node) resolveCodexClaims(held []runtimeowner.HeldCodexClaim) []runtimeowner.HeldCodexClaim {
	var out []runtimeowner.HeldCodexClaim
	for _, c := range held {
		if h := c.Home(); h != "" {
			if h = canonicalCodexHome(h, n.home); h == "" {
				continue
			}
			c = c.WithHome(h)
		}
		if ep := c.Endpoint(); ep != "" {
			if ep = codexclaims.CanonicalEndpoint(ep, n.home, realPath); ep == "" {
				continue
			}
			c = c.WithEndpoint(ep)
		}
		out = append(out, c)
	}
	return out
}

func (n *Node) codexClaimant(s proto.CodexServer, claims []runtimeowner.HeldCodexClaim) string {
	if len(claims) == 0 {
		return ""
	}
	endpoint := codexclaims.CanonicalEndpoint(s.Endpoint, n.home, realPath)
	for _, c := range claims {
		if (c.Home() == "" || c.Home() == s.Home) && (c.Endpoint() == "" || c.Endpoint() == endpoint) {
			return c.Runtime()
		}
	}
	return ""
}

func (n *Node) CodexClaims() func(proto.CodexServer) string {
	claims := n.resolveCodexClaims(n.runtimes.HeldCodexClaims())
	return func(s proto.CodexServer) string { return n.codexClaimant(s, claims) }
}

// releaseClaimedCodex is the runtime hello barrier. Claims are read inside the pool's attachment lock.
func (n *Node) releaseClaimedCodex() { n.codexPool.ReleaseClaimed() }
