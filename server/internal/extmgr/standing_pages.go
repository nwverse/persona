package extmgr

import "encoding/json"

// StandingPagesEnabled gates the experimental empty-query standing read.
// Only a configured primary that explicitly opts in receives this call.
func (h *Manager) StandingPagesEnabled() bool {
	if h == nil || !h.startedNow() || h.extensions == nil || h.extensions.reg == nil {
		return false
	}
	cfg := h.extensions.memory.EngineConfig()
	if cfg == nil || cfg.Primary == nil || !cfg.Primary.ShareQuery {
		return false
	}
	p := h.extensions.reg.Snapshot(cfg.Primary.Extension)
	if p == nil || !p.Record.Enabled {
		return false
	}
	var opt struct {
		Standing bool `json:"standing_pages"`
	}
	return json.Unmarshal(p.Record.Config, &opt) == nil && opt.Standing
}
