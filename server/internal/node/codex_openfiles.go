package node

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/codexrewrite"
)

func scanOpenRollouts(processes []codexdiscovery.Process) (map[int][]string, bool) {
	pids := make([]int, 0, len(processes))
	for _, p := range processes {
		if p.PID > 0 {
			pids = append(pids, p.PID)
		}
	}
	return codexrewrite.ScanOpenRollouts(pids, func() (map[int][]string, bool) { return scanOpenRolloutsOS(processes) })
}

type writerSnapshotDecision struct{ retry, incomplete bool }

func (n *Node) writerSnapshotDecision(pass *codexRound) writerSnapshotDecision {
	if n.codexPool == nil {
		return writerSnapshotDecision{}
	}
	var writers *codexhome.WriterSnapshot
	if pass != nil {
		writers = pass.writers
	}
	retry, incomplete := n.codexPool.WriterStatus(writers)
	return writerSnapshotDecision{retry: retry, incomplete: incomplete}
}
