package sessionlist

import (
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/resident/runtimewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Round shares lookup facts only for a single rebuild. A nil round performs fresh lookups.
type Round struct {
	// runtimes is the runtime session each Codex thread is listed as (runtimecodex.go); the list has that row, so the
	// thread's own is left out and its subagents hang off the session.
	runtimes    map[string]runtimewire.CodexThreadClaim
	runtimeRows map[string]*proto.Session
	// runtimeSnap captures unlisted runtime state and initial-list generation atomically with appendSessions.
	runtimeSnap runtimeowner.ListSnapshot
	// agentKinds maps a listed session id to its row's agent kind, so transcript lookup can skip a TRAE probe.
	agentKinds map[string]string
}

// RuntimeOf is the runtime session that names Codex thread as its conversation; the zero claim when none does.
func (p *Round) RuntimeOf(thread string) runtimewire.CodexThreadClaim {
	if p == nil || thread == "" {
		return runtimewire.CodexThreadClaim{}
	}
	return p.runtimes[thread]
}

// KnownNonTraexAgent reports whether this pass's list row for id is an agent other than TRAE, so a fresh cached
// transcript path needs no TRAE database probe. A nil pass or an id the pass did not tag answers false and preserves
// the probe, keeping every caller without list agent knowledge on the original lookup order.
func (p *Round) KnownNonTraexAgent(id string) bool {
	if p == nil || p.agentKinds == nil {
		return false
	}
	kind := p.agentKinds[id]
	return kind != "" && kind != string(proto.DriverFamilyTraex)
}

func (p *Round) Snapshot() runtimeowner.ListSnapshot { return p.runtimeSnap }
func (p *Round) RuntimeRow(id string) *proto.Session { return p.runtimeRows[id] }
func (p *Round) HasThreads() bool                    { return len(p.runtimes) > 0 }
func (p *Round) NoteAgent(id, kind string) {
	if p.agentKinds == nil {
		p.agentKinds = map[string]string{}
	}
	p.agentKinds[id] = kind
}
func (p *Round) TrackThreads(threads map[string]runtimewire.CodexThreadClaim) { p.runtimes = threads }
