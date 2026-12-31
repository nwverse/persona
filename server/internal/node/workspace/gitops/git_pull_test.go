package gitops

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGitPullFastForwardAndFreshStatus(t *testing.T) {
	f := newTestPullFixture(t)
	f.upstreamCommit(t)
	before, err := f.svc.GitStatus(context.Background(), f.local)
	if err != nil || before.Behind != 0 {
		t.Fatalf("cached upstream should not see new commit yet: %+v, %v", before, err)
	}
	result, err := f.svc.GitPull(context.Background(), f.local)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Updated || result.Status.Behind != 0 || result.Status.Ahead != 0 || len(result.Status.Commits) != 2 {
		t.Fatalf("status after pull: %+v", result)
	}
	if result.Status.Head.Hash != runTestGit(t, f.seed, "rev-parse", "HEAD") {
		t.Fatal("did not pull latest commit")
	}
	content, _ := os.ReadFile(filepath.Join(f.local, "app.txt"))
	if string(content) != "latest\n" {
		t.Fatal("working tree was not updated")
	}
	again, err := f.svc.GitPull(context.Background(), f.local)
	if err != nil || again.Updated {
		t.Fatalf("up-to-date pull should succeed without updating: %+v, %v", again, err)
	}
}

func TestGitPullRefusesDirtyTree(t *testing.T) {
	for _, kind := range []string{"modified", "staged", "untracked"} {
		t.Run(kind, func(t *testing.T) {
			f := newTestPullFixture(t)
			f.upstreamCommit(t)
			name := "app.txt"
			if kind == "untracked" {
				name = "draft.txt"
			}
			if err := os.WriteFile(filepath.Join(f.local, name), []byte("local draft\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if kind == "staged" {
				runTestGit(t, f.local, "add", name)
			}
			runTestGit(t, f.local, "config", "rebase.autoStash", "true")
			head := runTestGit(t, f.local, "rev-parse", "HEAD")
			_, err := f.svc.GitPull(context.Background(), f.local)
			if refusalCode(err) != opUncommitted {
				t.Fatalf("should refuse dirty tree: %v", err)
			}
			content, _ := os.ReadFile(filepath.Join(f.local, name))
			if string(content) != "local draft\n" || head != runTestGit(t, f.local, "rev-parse", "HEAD") {
				t.Fatal("local change or HEAD was modified")
			}
			if runTestGit(t, f.local, "stash", "list") != "" {
				t.Fatal("must not auto-stash")
			}
		})
	}
}

func TestGitPullRefusesDivergenceEvenWithRebaseConfigured(t *testing.T) {
	f := newTestPullFixture(t)
	f.upstreamCommit(t)
	f.commit(t, f.local, "local.txt", "local commit\n")
	runTestGit(t, f.local, "config", "pull.rebase", "true")
	runTestGit(t, f.local, "config", "branch.main.rebase", "true")
	runTestGit(t, f.local, "config", "merge.autoStash", "true")
	head := runTestGit(t, f.local, "rev-parse", "HEAD")
	_, err := f.svc.GitPull(context.Background(), f.local)
	if refusalCode(err) != opNotFastForward || !strings.Contains(err.Error(), "fast-forward") {
		t.Fatalf("should refuse divergence: %v", err)
	}
	if runTestGit(t, f.local, "rev-parse", "HEAD") != head || runTestGit(t, f.local, "status", "--porcelain") != "" {
		t.Fatal("must not auto-rebase or leave merge state")
	}
}

func TestGitPullPreservesStashes(t *testing.T) {
	f := newTestPullFixture(t)
	if err := os.WriteFile(filepath.Join(f.local, "app.txt"), []byte("draft\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, f.local, "stash", "push")
	stash := runTestGit(t, f.local, "rev-parse", "refs/stash")
	f.upstreamCommit(t)
	result, err := f.svc.GitPull(context.Background(), f.local)
	if err != nil || !result.Updated || result.Status.Stashes != 1 {
		t.Fatalf("existing stash must not block pull: %+v, %v", result, err)
	}
	if runTestGit(t, f.local, "rev-parse", "refs/stash") != stash {
		t.Fatal("existing stash was modified")
	}
}

func TestGitPullRefusesUnsupportedStates(t *testing.T) {
	for _, state := range []string{"detached", "no-upstream", "not-repo", "missing-remote"} {
		t.Run(state, func(t *testing.T) {
			f := newTestPullFixture(t)
			cwd := f.local
			switch state {
			case "detached":
				runTestGit(t, cwd, "checkout", "--detach")
			case "no-upstream":
				runTestGit(t, cwd, "branch", "--unset-upstream")
			case "not-repo":
				cwd = t.TempDir()
			case "missing-remote":
				runTestGit(t, cwd, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "missing.git"))
			}
			head := runTestGit(t, f.local, "rev-parse", "HEAD")
			if _, err := f.svc.GitPull(context.Background(), cwd); err == nil {
				t.Fatal("expected visible failure")
			}
			if head != runTestGit(t, f.local, "rev-parse", "HEAD") {
				t.Fatal("HEAD changed after failure")
			}
		})
	}
}

func TestGitTimedCancellationAndTimeout(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := gitTimed(ctx, t.TempDir(), time.Second, "status"); !errors.Is(err, context.Canceled) {
		t.Fatalf("must preserve cancellation cause: %v", err)
	}
	if _, err := gitTimed(context.Background(), t.TempDir(), time.Nanosecond, "status"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("must return timeout: %v", err)
	}
}
