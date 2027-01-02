package gitops

import (
	"path/filepath"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhierarchy"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
)

// ProjectRoot resolves a desktop or Codex session directory to its repository
// root, sharing the node's bounded cache and in-flight probes across both.
func ProjectRoot(cwd string, cache map[string]string) string {
	return codexhierarchy.SharedProjectRoots(func(clean string) (string, string) {
		return codexhierarchy.ResolveRoot(clean, func(path string) string {
			return localpath.ResolveExisting(path, filepath.EvalSymlinks)
		}, localws.Git)
	}).Resolve(cwd, cache)
}
