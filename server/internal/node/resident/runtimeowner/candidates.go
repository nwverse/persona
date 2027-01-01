package runtimeowner

import (
	"slices"

	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
)

// CandidateView pins a decision to one connection and the advertisement and profile observed on it.
type CandidateView struct {
	conn  *Conn
	facts Facts
}

func (c *Conn) Candidate() CandidateView { return CandidateView{conn: c, facts: c.Facts()} }

func Incoming(c *Conn, hello runtimewire.Hello) CandidateView {
	f := c.Facts()
	f.hello = hello.Clone()
	return CandidateView{conn: c, facts: f}
}

func (p CandidateView) Conn() *Conn              { return p.conn }
func (p CandidateView) Hello() runtimewire.Hello { return p.facts.Hello() }
func (p CandidateView) Daemon() bool             { return p.facts.daemon != "" }
func (p CandidateView) Identity() Facts          { return p.facts }

func (p CandidateView) matchesLocked(c *Conn) bool {
	return p.conn == c && p.facts.profileGen == c.profileGen && p.facts.helloGen == c.helloGen &&
		p.facts.hello.Runtime == c.hello.Runtime && p.facts.hello.Instance == c.hello.Instance &&
		p.facts.hello.CompanionHash == c.hello.CompanionHash
}

// HelloClaim carries only the peers observed by this attempt. A later matching
// bridge may supersede the previous same-name decision, never its drain.
type HelloClaim struct {
	replacements   []CandidateView
	yielded        []CandidateView
	desktop        *Conn
	builtin, local bool
}

func (a *HelloClaim) Replace(peers ...CandidateView) { a.replacements = slices.Clone(peers) }
func (a *HelloClaim) Yield(peer CandidateView, desktop bool) {
	a.yielded = append(a.yielded, peer)
	if desktop {
		a.desktop = peer.conn
	}
}

func (a *HelloClaim) AgyOrigin(builtin, local bool) { a.builtin, a.local = builtin, local }

func (a *HelloClaim) replacesLocked(c *Conn) bool {
	for _, p := range a.replacements {
		if p.matchesLocked(c) {
			return true
		}
	}
	return false
}

// Candidates are the active connections that said hello and have not ended.
func (b *Directory) Candidates() []CandidateView {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]CandidateView, 0, len(b.conns))
	for _, h := range b.conns {
		if !b.readyMemberLocked(h) {
			continue
		}
		out = append(out, CandidateView{conn: h, facts: h.Facts()})
	}
	return out
}

// RetireOutdated immediately revokes p's authority and ownership under b.mu if it is still the active connection that said p's hello.
// The connection stays in b.conns until Remove runs on disconnect so per-connection cleanup still executes.
func (b *Directory) RetireOutdated(p CandidateView) bool {
	if b == nil || p.conn == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.memberLocked(p.conn) {
		return false
	}
	p.conn.mu.Lock()
	if !p.conn.ready || p.conn.daemon != "" || !p.matchesLocked(p.conn) {
		p.conn.mu.Unlock()
		return false
	}
	rtID := p.conn.hello.Runtime
	isDesktop := IsAgyDesktopRuntimeHello(p.conn.hello)
	// Revocation removes the live owner now. Only disconnect releases its
	// leases, after checking whether someone took them over in between.
	p.conn.retiredLeases = b.ownedLocked(p.conn)
	p.conn.ready = false
	p.conn.superseded = true
	p.conn.mu.Unlock()
	b.drainConnWorkersLocked(p.conn)
	b.leftUnlisted(rtID)
	b.leftCodexClaims(rtID)
	if isDesktop {
		b.desktopMembershipRev++
	}
	b.recomputeOwners()
	return true
}
