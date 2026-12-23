package node

import "github.com/nwverse/persona/server/internal/node/codexrewrite"

func scanOpenRollouts(processes []codexProcess) (map[int][]string, bool) {
	pids := make([]int, 0, len(processes))
	for _, p := range processes {
		if p.pid > 0 {
			pids = append(pids, p.pid)
		}
	}
	return codexrewrite.ScanOpenRollouts(pids, func() (map[int][]string, bool) { return scanOpenRolloutsOS(processes) })
}

func (n *Node) writerSnapshotStatus(pass *codexListPass) (replaced, incomplete bool) {
	if n.codices == nil {
		return false, false
	}
	n.codices.mu.Lock()
	defer n.codices.mu.Unlock()
	if pass == nil || pass.writers == nil {
		return false, n.codices.writers.Incomplete(n.codices.writerScan, nil)
	}
	return pass.writers.ReplacedBy(n.codices.writers), n.codices.writers.Incomplete(n.codices.writerScan, pass.writers)
}
