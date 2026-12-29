package gitops

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/proto"
)

// The Git panel's diff and versions show a file's content, so they refuse what file.read refuses: an untracked key
// in a repository, a home kept in Git with its credentials folders, a pattern for a path (#5252). Other files diff as
// before.
func TestGitDiffAndBlobGuardPaths(t *testing.T) {
	home := testGitEnv(t)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache")) // GitBlob writes there on Linux
	svc := New(newTestDeps(home))
	write := func(rel, body string) {
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A home kept in Git (dotfiles), with a project in it.
	runTestGit(t, home, "init", "-q", "--initial-branch=main")
	write("notes.md", "plain\n")
	write(".aws/credentials", "SECRET-AWS\n")
	write("code/repo/main.go", "package main\n")
	runTestGit(t, home, "add", "--", "notes.md", ".aws/credentials")
	runTestGit(t, home, "commit", "-q", "-m", "Add sample files")
	write(".aws/credentials", "SECRET-AWS-2\n") // a change to a tracked secret
	write(".ssh/config", "Host secret\n")       // untracked
	write("code/repo/id_ed25519", "SECRET-KEY\n")
	write("notes.md", "plain, edited\n")
	ctx := context.Background()

	for _, c := range []struct{ cwd, path string }{
		{"~", ".ssh/config"},
		{"~", ".aws/credentials"},
		{"~", "code/repo/id_ed25519"},
		{filepath.Join(home, "code/repo"), "code/repo/id_ed25519"}, // the path is the repository root's
	} {
		for _, staged := range []bool{false, true} {
			d, _, err := svc.GitDiff(ctx, c.cwd, c.path, staged)
			if !errors.Is(err, localpath.ErrOffLimits) {
				t.Errorf("git.diff %s (staged %v): %q %v, want refused", c.path, staged, d, err)
			}
		}
	}
	// A pattern is one file's name, not every changed file (".aws/credentials" among them); a folder is every changed
	// file under it, each guarded.
	runTestGit(t, home, "add", "--", "code/repo/id_ed25519")
	write("code/repo/id_ed25519", "SECRET-KEY-2\n") // tracked, changed again: staged and unstaged diffs
	for _, p := range []string{"*", ":(glob)**", ".aws/*", ".", "./", "code", "code/", "code/repo", ".aws", ""} {
		for _, staged := range []bool{false, true} {
			s, _, err := svc.GitDiff(ctx, "~", p, staged)
			if strings.Contains(s, "SECRET") {
				t.Errorf("git.diff %q (staged %v) shows a guarded file: %v", p, staged, err)
			}
		}
	}
	// A guarded file that is gone is still refused (its diff is its whole old content).
	if err := os.Remove(filepath.Join(home, ".aws/credentials")); err != nil {
		t.Fatal(err)
	}
	if d, _, err := svc.GitDiff(ctx, "~", ".aws/credentials", false); !errors.Is(err, localpath.ErrOffLimits) {
		t.Errorf("git.diff of a deleted secret: %q %v", d, err)
	}
	if b, err := svc.GitBlob(ctx, proto.GitBlobRequest{Cwd: "~", Path: ".aws/credentials", Rev: "INDEX"}); !errors.Is(err, localpath.ErrOffLimits) {
		t.Errorf("git.blob INDEX of a deleted secret: %+v %v", b, err)
	}
	if got := gitSubcommand([]string{"-c", "pull.rebase=false", "pull", "--ff-only"}); got != "pull" {
		t.Errorf("gitSubcommand: %q", got)
	}
	if d, _, err := svc.GitDiff(ctx, "~", "notes.md", false); err != nil || !strings.Contains(d, "+plain, edited") {
		t.Errorf("git.diff notes.md: %q %v", d, err)
	}
	if d, _, err := svc.GitDiff(ctx, "~", "code/repo/main.go", false); err != nil || !strings.Contains(d, "+package main") {
		t.Errorf("git.diff of an untracked plain file: %q %v", d, err)
	}

	if b, err := svc.GitBlob(ctx, proto.GitBlobRequest{Cwd: "~", Path: ".aws/credentials", Rev: "HEAD"}); !errors.Is(err, localpath.ErrOffLimits) {
		t.Errorf("git.blob .aws/credentials: %+v %v, want refused", b, err)
	}
	if b, err := svc.GitBlob(ctx, proto.GitBlobRequest{Cwd: "~", Path: "notes.md", Rev: "HEAD"}); err != nil || b.Missing || b.Path == "" {
		t.Errorf("git.blob notes.md: %+v %v", b, err)
	}
}
