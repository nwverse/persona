package node

import (
	"path/filepath"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
)

// codexTranscriptGlob is the test-injectable rollout glob seam (also used by the home-index helper).
var codexTranscriptGlob = filepath.Glob

func (n *Node) oldCodexTranscriptIn(id string, pass *rolloutRound) string {
	path, _ := n.codexPool.ResolveOpaqueTranscript(id, n.opaqueTranscriptLookup(),
		func(home string) bool {
			return pass.reads().HomeUnavailable(home) || pass.reads().RefreshingRollouts(home)
		},
		func(home string, failure codexhome.HomeFailure) { pass.reads().MarkHomeUnavailable(home, failure) })
	return path
}

// opaqueTranscriptLookup returns the node's shared opaque-id resolver.
func (n *Node) opaqueTranscriptLookup() *codexhistory.OpaqueLookup {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.opaqueLookup == nil {
		n.opaqueLookup = codexhistory.NewOpaqueLookup(codexhistory.WithOpaqueGlob(func(p string) ([]string, error) { return codexTranscriptGlob(p) }), codexhistory.WithOpaqueLog(n.logf), codexhistory.WithOpaqueThreadID(codexhistory.RolloutThreadID))
	}
	return n.opaqueLookup
}
