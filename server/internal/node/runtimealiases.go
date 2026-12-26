package node

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/runtimereg"
)

// A runtime's session listed under an id of its own whose conversation is a
// Claude transcript here went by other ids on this machine: the transcript's
// and the sessions Paseo forked it from. The fork-line cache, reader and alias
// merge rules live in runtimereg; this file keeps the node transcript-path wiring.

func (n *Node) aliasesOf(id, t string, earlier []string, listed func(string) bool) []string {
	var line []string
	if p := n.ownTranscriptPath(t); p != "" && n.runtimes != nil {
		line = n.runtimes.forkLineCache().Line(p, n.ownTranscriptPath, validID)
	}
	return runtimereg.AliasesOf(id, t, earlier, listed, line)
}

// forkedFrom is the session the transcript at path was forked from.
func forkedFrom(path string) (parent string, whole bool) {
	return runtimereg.ForkedFrom(path, validID)
}
