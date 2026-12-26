package gitops

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestPassMemoReusesWorkspaceAndGitPerCwd(t *testing.T) {
	home := t.TempDir()
	writeGitFile(t, filepath.Join(home, ".git"), "")
	repo := filepath.Join(home, "app")
	writeGitFile(t, filepath.Join(repo, ".git", "HEAD"), "ref: refs/heads/main\n")

	old := gitPlaces
	gitPlaces = newGitPlaceCache(physicalGitPlace)
	defer func() { gitPlaces = old }()
	awaitGitPlace(t, gitPlaces, repo)

	var memo PassMemo
	wsCalls := 0
	wsCwd := func(cwd string) string {
		wsCalls++
		return cwd + "/ws"
	}

	s1 := proto.Session{SessionID: "s1", Cwd: repo}
	s2 := proto.Session{SessionID: "s2", Cwd: repo}
	memo.Fill(&s1, wsCwd)
	memo.Fill(&s2, wsCwd)

	if wsCalls != 1 {
		t.Fatalf("wsCwd called %d times for identical cwd, want 1", wsCalls)
	}
	if s1.WorkspaceCwd != repo+"/ws" || s2.WorkspaceCwd != repo+"/ws" {
		t.Fatalf("unexpected WorkspaceCwd: s1=%q s2=%q", s1.WorkspaceCwd, s2.WorkspaceCwd)
	}
	wantRoot, err := filepath.EvalSymlinks(repo)
	if err != nil {
		wantRoot = repo
	}
	if s1.Branch != "main" || s2.Branch != "main" || s1.RepoRoot != wantRoot || s2.RepoRoot != wantRoot {
		t.Fatalf("unexpected git place: s1=(%q,%q) s2=(%q,%q) wantRoot=%q", s1.RepoRoot, s1.Branch, s2.RepoRoot, s2.Branch, wantRoot)
	}

	// Empty cwd must clear any stale WorkspaceCwd without invoking wsCwd.
	s3 := proto.Session{SessionID: "s3", WorkspaceCwd: "/stale"}
	memo.Fill(&s3, wsCwd)
	if wsCalls != 1 || s3.WorkspaceCwd != "" {
		t.Fatalf("empty cwd should clear WorkspaceCwd without calling wsCwd: calls=%d ws=%q", wsCalls, s3.WorkspaceCwd)
	}
	_ = os.RemoveAll(home)
}
