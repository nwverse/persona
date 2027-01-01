package codexterminal

import (
	"sync"
)

type Processes struct {
	mu     sync.Mutex
	byPane map[string]PanePID
}

func (p *Processes) Clear() { p.mu.Lock(); defer p.mu.Unlock(); p.byPane = nil }
func (p *Processes) Lookup(pane string) (PanePID, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	v, ok := p.byPane[pane]
	return v, ok
}

func (p *Processes) Remember(pane string, v PanePID) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.byPane == nil {
		p.byPane = make(map[string]PanePID)
	}
	p.byPane[pane] = v
}

// ForPID returns only start marks to verify outside the cache lock.
func (p *Processes) ForPID(pid int) map[string]string {
	p.mu.Lock()
	defer p.mu.Unlock()
	matches := map[string]string{}
	for pane, cached := range p.byPane {
		if cached.PID == pid {
			matches[pane] = cached.Start
		}
	}
	return matches
}
