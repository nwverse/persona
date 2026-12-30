package node

// Minimal test-only bridge declarations retained solely for root tests outside this slice's write scope
// (gitstash_test.go, gitwrite_test.go, testkit_shard_workspace_test.go, claude_desktop_catalog_test.go).

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/workspace/gitops"
)

// Wire code constants referenced by gitstash_test.go and gitwrite_test.go.
const (
	gitCodeConflict        = gitops.GitCodeConflict
	gitCodeDetached        = gitops.GitCodeDetached
	gitCodeHook            = gitops.GitCodeHook
	gitCodeNoBranch        = gitops.GitCodeNoBranch
	gitCodeNoStash         = gitops.GitCodeNoStash
	gitCodeNothingStaged   = gitops.GitCodeNothingStaged
	gitCodeNoUpstream      = gitops.GitCodeNoUpstream
	gitCodeRejected        = gitops.GitCodeRejected
	gitCodeStashConflicted = gitops.GitCodeStashConflicted
	gitCodeStashStale      = gitops.GitCodeStashStale
)

func stashRefBackend(out string) string { return gitops.StashRefBackend(out) }

// writeGitFile creates a parent directory and writes body, as the Git fixture layouts expect.
func writeGitFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// physicalTempDir is t.TempDir() by its physical path (macOS /tmp is a symlink), which is how a Git place names it.
func physicalTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// awaitGitPlace forces a lookup, waits for any in-flight read, and returns the completed place.
func awaitGitPlace(t *testing.T, cache *gitops.PlaceCache, cwd string) gitops.Place {
	t.Helper()
	cache.Lookup(cwd)
	if pending := cache.Pending(cwd); pending != nil {
		select {
		case <-pending:
		case <-time.After(2 * time.Second):
			t.Fatal("Git decoration did not complete")
		}
	}
	return cache.Lookup(cwd)
}
