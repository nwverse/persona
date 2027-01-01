package ccplugin

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
)

// PaneAsks serializes reads and answers for each terminal's plugin prompt.
type PaneAsks struct {
	mu    sync.Mutex
	panes map[string]*paneAsk
}

type paneAsk struct {
	touched, looked, at time.Time
	looking, busy       bool
	rev, why            string
}

// pane returns p's state for pane, creating it and evicting untouched idle panes. Callers hold p.mu.
func (p *PaneAsks) pane(pane string, now time.Time) *paneAsk {
	if p.panes == nil {
		p.panes = map[string]*paneAsk{}
	}
	for k, s := range p.panes {
		if k != pane && claude.PluginAskPaneEvictable(s.busy, s.looking, s.touched, now) {
			delete(p.panes, k)
		}
	}
	s := p.panes[pane]
	if s == nil {
		s = &paneAsk{}
		p.panes[pane] = s
	}
	s.touched = now
	return s
}

// Begin takes rev in pane up; false while answering or taken up within pluginAskAgain.
func (p *PaneAsks) Begin(pane, rev string, now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.pane(pane, now)
	if !claude.PluginAskBeginAllowed(s.busy, s.rev, rev, s.at, now) {
		return false
	}
	s.busy = true
	return true
}

// End records how rev was left ("" answered); changed reports a new reason for one log line.
func (p *PaneAsks) End(pane, rev, why string, now time.Time) (changed bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.pane(pane, now)
	changed = claude.PluginAskEndChanged(s.rev, s.why, rev, why)
	s.busy, s.rev, s.at, s.why = false, rev, now, why
	return changed
}

// Due starts a lone screen read; false while one runs or one started within every.
func (p *PaneAsks) Due(pane string, now time.Time, every time.Duration) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.pane(pane, now)
	if !claude.PluginAskDueAllowed(s.looking, s.looked, now, every) {
		return false
	}
	s.looking, s.looked = true, now
	return true
}

func (p *PaneAsks) DoneLooking(pane string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if s := p.panes[pane]; s != nil {
		s.looking = false
	}
}

// Settled reports that an attempt has finished and no answer is in flight.
func (p *PaneAsks) Settled(pane string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.panes[pane]
	return s != nil && !s.busy && !s.at.IsZero()
}
