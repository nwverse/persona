package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

// Fits: p, no older than maxAge, can go on as the process of the conversation that needs need, as if it had been started
// for it now.
func (p *Process) Fits(need agentexec.SpareNeed, maxAge time.Duration) bool {
	s := p.StartedWith()
	if !p.Alive() || time.Since(s.Born) > maxAge || s.Launcher != need.Launcher || s.Cwd != need.Cwd || !p.MadeFor(need.Fingerprint) ||
		ToolSearchStale(s.Agent, s.ToolSearchOff, need.ToolSearchRefused) || p.CurrentCategories() != need.Categories {
		return false
	}
	switch s.Agent {
	case "claude":
		return s.WritePolicy.Equal(need.WritePolicy) && need.SameProfile && s.MCPRevision == need.MCPRevision && !p.NoAskStale()
	case "codex":
		return s.WritePolicy.Equal(need.WritePolicy)
	case string(proto.DriverFamilyTraex): // it was told whose conversation it runs as it started
		return false
	}
	return true
}

// TakesModeEachTurn: p's permission mode goes with every turn, so it was started without one.
func (p *Process) TakesModeEachTurn() bool { return p.start.Agent == "codex" }

// SpareNeed completes host facts with the profile selected for this start.
// nil means the launcher has not supplied a profile. A selected empty path
// is the default Claude profile, which is a valid match.
func (o *Owner) SpareNeed(p *Process, dataDir string, selected *string, facts agentexec.SpareNeed) agentexec.SpareNeed {
	with := p.StartedWith()
	facts.SameProfile = selected != nil && SameAssistantProfile(p.ConfigDir(), *selected)
	facts.MCPRevision = o.MCPRevision(with.Cwd)
	facts.ToolSearchRefused = DefaultToolSearchRefusals().Refused(dataDir, with.Launcher, p.RunningModel(), with.Endpoint)
	return facts
}

// AdoptSpare checks the exact process examined by the catalog read. Removal
// from the spare slot and publication under its conversation are atomic.
func (s Seat) AdoptSpare(p *Process, stale bool, need agentexec.SpareNeed, execution modelswitch.Execution) *Process {
	o := s.owner
	if stale {
		if o.discardSpare(p) {
			p.Stop()
		}
		return nil
	}
	if execution.Origin == "inbox" || execution.Visitor || p.start.Visitor || !p.Fits(need, SpareMaxAge) {
		return nil
	}
	if s.at != nil {
		s.at.mu.Lock()
		defer s.at.mu.Unlock()
	}
	o.mu.Lock()
	if o.spare != p || !p.Attributable() || p.Stopped() {
		o.mu.Unlock()
		return nil
	}
	id, _ := ExitSnapshot(p)
	o.registerLocked(id, "", p)
	o.spare = nil
	o.mu.Unlock()
	if s.at != nil {
		s.keepLocked(id, p)
	}
	return p
}

// discardSpare detaches only the process that was found stale.
func (o *Owner) discardSpare(p *Process) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.spare != p {
		return false
	}
	o.spare = nil
	return true
}

// RefreshSpare removes an incompatible or ageing spare. A concurrent warm
// wins over this older observation.
func (o *Owner) RefreshSpare(p *Process, need agentexec.SpareNeed) bool {
	if p.Fits(need, SpareMaxAge/2) || !o.discardSpare(p) {
		return false
	}
	p.Stop()
	return true
}
