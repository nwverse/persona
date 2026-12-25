package node

import nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"

// instructionsDigest delegates to the Wave 12-1 assistant subpackage.
func instructionsDigest(dir string) string {
	return nodeassistant.InstructionsDigest(dir)
}

// instructionsStale is the assistantProc-bound adapter for the moved pure
// predicate; the process state stays in the node root.
func (p *assistantProc) instructionsStale() bool {
	return nodeassistant.InstructionsStale(p.agent, p.cwd, p.instructions, p.noAskSkills, p.noAsk)
}
