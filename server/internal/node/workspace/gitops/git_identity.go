package gitops

import (
	"context"
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"strings"

	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/node/workspace"
	"github.com/nwverse/persona/server/internal/proto"
)

// gitIdentity reads only local metadata. Unlike full status, it never scans changed files or commit history.
func (n *Service) GitIdentity(ctx context.Context, cwd string) (proto.RepositoryIdentity, error) {
	// Resolve symlinks before gitDir cleans dot segments so link/.. follows the real filesystem.
	if cwd == "~" || strings.HasPrefix(cwd, "~/") {
		cwd = n.d.Home() + strings.TrimPrefix(cwd, "~")
	}
	physical, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return proto.RepositoryIdentity{}, err
	}
	dir, err := n.GitDir(physical)
	if err != nil {
		return proto.RepositoryIdentity{}, err
	}
	result := proto.RepositoryIdentity{Version: 1, Cwd: realPath(dir), PathResolved: true}
	root, err := git(ctx, result.Cwd, "rev-parse", "--show-toplevel")
	if err != nil && strings.Contains(err.Error(), "not a git repository (or any ") {
		result.NonRepoVerified = true
		return result, nil
	} else if err != nil {
		return proto.RepositoryIdentity{}, err
	}
	result.Root = realPath(strings.TrimSpace(root))
	common, err := git(ctx, result.Root, "rev-parse", "--git-common-dir")
	if err != nil {
		return proto.RepositoryIdentity{}, err
	}
	if common = strings.TrimSpace(common); !filepath.IsAbs(common) {
		common = filepath.Join(result.Root, common)
	}
	result.CommonDir, result.IsRepo = realPath(common), true
	// Announce support independently of a successful read so a failure cannot look like an older node.
	result.CommonDirFingerprintSupported = true
	if id, err := localws.FileID(result.CommonDir); err == nil {
		result.CommonDirFingerprint = fmt.Sprintf("%x", sha256.Sum256([]byte(id)))
	}
	if head, err := git(ctx, result.Root, "rev-parse", "--verify", "HEAD^{commit}"); err == nil {
		result.HeadOID = strings.TrimSpace(head)
	}
	if origin, err := git(ctx, result.Root, "config", "--get", "remote.origin.url"); err == nil {
		result.Origin = workspace.CanonicalGitOrigin(strings.TrimSpace(origin), result.Root)
	}
	return result, nil
}
