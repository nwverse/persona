// Package usagemeter identifies agents whose usage the node can reconstruct from local records.
//
//persona:layer library
package usagemeter

import "slices"

// FileAgents returns a fresh list so callers can sort it or include legacy rows with no agent.
func FileAgents() []string {
	return []string{"claude", "codex", "traex", "pi", "omp", "opencode", "agy"}
}

// FileMetered keeps runtime event admission and full-window replacement on the same boundary.
func FileMetered(agent string) bool { return slices.Contains(FileAgents(), agent) }
