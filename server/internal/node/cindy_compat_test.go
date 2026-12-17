package node

import "github.com/nwverse/persona/server/internal/agentexec/cindy"

// Test-only compatibility aliases for Cindy symbols that other node test files
// (e.g. the shared Orca preview test) exercise. The implementation lives in
// server/internal/agentexec/cindy; these keep the node harness tests compiling.

type cindyDBRow = cindy.DBRow

func mapCindySessionRow(r cindyDBRow, isRunning, isBlocked bool, aliases map[string]string) (map[string]any, string) {
	return cindy.MapSessionRow(r, isRunning, isBlocked, aliases)
}
