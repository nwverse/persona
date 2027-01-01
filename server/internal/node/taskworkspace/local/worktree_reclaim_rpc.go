package local

import (
	"context"

	"github.com/nwverse/persona/server/internal/proto"
)

// worktreeReclaimParams is worktree.reclaim's request: the worktree's folder
// and the branch it must be on. The type stays private to this owner; the root
// RPC table binds it through the generic localRPC adapter.
type worktreeReclaimParams struct {
	Path   string `json:"path"`
	Branch string `json:"branch"`
}

// WorktreeReclaimRPC keeps the wire request shape at the owner boundary.
func (n *Service) WorktreeReclaimRPC(ctx context.Context, p worktreeReclaimParams) (proto.WorktreeReclaimed, error) {
	return n.WorktreeReclaim(ctx, p.Path, p.Branch)
}
