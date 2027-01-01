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
		func(home string) bool { return pass.homeUnavailable(home) || pass.refreshingRollouts(home) },
		func(home string, failure codexhome.HomeFailure) { pass.markHomeUnavailable(home, failure) })
	return path
}

// opaqueTranscriptLookup returns the node's shared opaque-id resolver.
func (n *Node) opaqueTranscriptLookup() *codexhistory.OpaqueLookup {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.opaqueLookup == nil {
		n.opaqueLookup = codexhistory.NewOpaqueLookup(codexhistory.WithOpaqueGlob(func(p string) ([]string, error) { return codexTranscriptGlob(p) }), codexhistory.WithOpaqueLog(n.logf), codexhistory.WithOpaqueThreadID(rolloutThreadID))
	}
	return n.opaqueLookup
}
