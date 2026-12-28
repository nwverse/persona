package node

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// Pure GitIdentity worktree, clone, symlink and broken-gitdir behavior is covered in
// server/internal/node/workspace/gitops/git_identity_test.go. This test exercises the node RPC
// dispatch for git.status with identity_only=true.
func TestGitIdentityRPCStatusIdentityOnly(t *testing.T) {
	f := newPullFixture(t)
	params, _ := json.Marshal(map[string]any{"cwd": f.local, "identity_only": true})
	out, err := f.node.handle(context.Background(), "git.status", params)
	if err != nil {
		t.Fatal(err)
	}
	identity, ok := out.(proto.RepositoryIdentity)
	if !ok || identity.Version != 1 || !identity.PathResolved || !identity.IsRepo ||
		identity.CommonDirFingerprint == "" || identity.Root != realPath(f.local) {
		t.Fatalf("identity-only response: %#v", out)
	}
}
