package node

import (
	"context"
	"encoding/json"
)

// Blocked Codex home directories (#24650): parallel to claudedirs.go's blocked Claude Code config directories.
// Matching CODEX_HOME directories are excluded from process discovery, codex_inventory persistence, hooks.json
// installation, SQLite/rollout indexing, remote attachment and session listing. The node's own default home
// (~/.codex / LegacyHome) is never blocked.

// The codex.dirs.list node RPC: every Codex home directory the node knows, blocked ones marked (#24650). Not bound to a
// session, so it is answered from the method table (node_methods.go), not a case in Node.handleMethod.
func init() { nodeRPC("codex.dirs.list", (*Node).codexDirsList) }

// codexDirsList answers the codex.dirs.list node RPC with listCodexDirs. It takes no params.
func (n *Node) codexDirsList(_ context.Context, _ json.RawMessage) (map[string]any, error) {
	return map[string]any{"dirs": n.codexPool.Directories()}, nil
}
