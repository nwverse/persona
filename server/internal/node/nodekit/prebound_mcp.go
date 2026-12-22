package nodekit

import (
	"strings"
	"sync"
)

// PreboundMCP maps a newly started runtime session id (for example an Antigravity runtime id) to its
// hub-prebound new_session_id so turn-1 MCP discovery and tool calls before assistant.send returns stay
// attributed to the pre-registered session.
type PreboundMCP struct {
	mu      sync.RWMutex
	entries map[string]string
}

// Note records preboundID for sessionID when enabled and both are non-empty and distinct.
func (p *PreboundMCP) Note(sessionID, preboundID string, enabled bool) {
	if !enabled || p == nil || sessionID == "" || preboundID == "" || sessionID == preboundID {
		return
	}
	p.mu.Lock()
	if p.entries == nil {
		p.entries = map[string]string{}
	}
	p.entries[sessionID] = preboundID
	p.mu.Unlock()
}

// Resolve returns the prebound session id for id (stripping any subagentSep suffix) or id itself when none is noted.
func (p *PreboundMCP) Resolve(id, subagentSep string) string {
	if p == nil || id == "" {
		return id
	}
	lookup := id
	if subagentSep != "" {
		if parent, _, ok := strings.Cut(id, subagentSep); ok {
			lookup = parent
		}
	}
	p.mu.RLock()
	prebound := p.entries[lookup]
	p.mu.RUnlock()
	if prebound != "" {
		return prebound
	}
	return id
}
