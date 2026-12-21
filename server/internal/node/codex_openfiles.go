package node

import "github.com/nwverse/persona/server/internal/node/codexrewrite"

// Only file names of the selected processes are retained. A failed scan cannot
// establish the absence of a writer, even when some descriptors were readable.
func scanOpenRollouts(processes []codexProcess) (map[int][]string, bool) {
	pids := make([]int, 0, len(processes))
	for _, p := range processes {
		if p.pid > 0 {
			pids = append(pids, p.pid)
		}
	}
	return codexrewrite.ScanOpenRollouts(pids, func() (map[int][]string, bool) { return scanOpenRolloutsOS(processes) })
}

// A later discovery may already be in flight while a slow descriptor listing
// finishes. Only the latest scan may retire a known holder. A partial result
// preserves negative evidence for resume without inheriting control rights.
func (r *codexRegistry) publishWritersLocked(scan uint64, complete bool, holders, endpoints map[string]string, canQuit map[string]bool) bool {
	if scan != r.writerScan {
		return false
	}
	if !complete {
		for id, holder := range r.liveRollouts {
			if holders[id] == "" {
				holders[id] = holder
			}
		}
		for id := range holders {
			canQuit[id] = false
		}
	}
	r.liveRollouts, r.liveEndpoints, r.liveCanQuit = holders, endpoints, canQuit
	r.writers = codexWriterSnapshot{scan: scan, incomplete: !complete}
	return true
}

type codexWriterSnapshot struct {
	scan       uint64
	incomplete bool
}

func (n *Node) writersIncomplete(pass *codexListPass) bool {
	if n.codices == nil {
		return false
	}
	n.codices.mu.Lock()
	current := n.codices.writers
	pending := current.scan != n.codices.writerScan
	n.codices.mu.Unlock()
	return pending || current.incomplete || (pass != nil && pass.writers != nil && *pass.writers != current)
}
