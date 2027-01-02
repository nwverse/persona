package node

import (
	"os"
)

// codexEffortRow fills in a Codex session's effort and the levels the phone may pick, when the phone drives it through
// its app-server; m is its rollout's meta (zero without one).
func (n *Node) codexEffortRow(id string, efforts *[]string, effort *string, m quickMeta) {
	// Readback is independent of control support: a terminal-only session still records its actual effort.
	*effort = m.effort
	c, t, ok := n.codexPool.EffortThread(id)
	if !ok {
		return
	}
	model := n.codexPool.ModelNow(id, c, t, m.model)
	*efforts = c.Efforts(model)
	if len(*efforts) > 0 {
		*effort = n.codexPool.EffortNow(id, c, t, m.effort)
	} else {
		*effort = ""
	}
}

// metaOf is a session's transcript (rollout) meta, zero without one.
func (n *Node) metaOf(id string) quickMeta {
	if p := n.TranscriptPath(id); p != "" {
		if st, err := os.Stat(p); err == nil {
			return n.meta(p, st)
		}
	}
	return quickMeta{}
}
