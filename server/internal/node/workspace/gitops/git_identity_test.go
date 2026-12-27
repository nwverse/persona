package gitops

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestGitIdentitySourceReplacement(t *testing.T) {
	dir := t.TempDir()
	source, other := filepath.Join(dir, "source"), filepath.Join(dir, "other")
	for _, name := range []string{source, other} {
		if _, err := git(t.Context(), dir, "init", "-b", "main", name); err != nil {
			t.Fatal(err)
		}
	}
	read := func() proto.RepositoryIdentity {
		t.Helper()
		id, err := New(nil).GitIdentity(t.Context(), source)
		if err != nil || id.CommonDirFingerprint == "" {
			t.Fatalf("identity: %+v, %v", id, err)
		}
		return id
	}
	first := read()
	original := filepath.Join(dir, "original")
	if err := os.Rename(source, original); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(other, source); err != nil {
		t.Fatal(err)
	}
	replaced := read()
	if first.CommonDir != replaced.CommonDir || first.CommonDirFingerprint == replaced.CommonDirFingerprint {
		t.Fatalf("same-path replacement: %+v -> %+v", first, replaced)
	}
	if err := os.Rename(source, other); err != nil {
		t.Fatal(err)
	}
	link := func(target string) {
		t.Helper()
		if err := os.Symlink(target, source); err != nil {
			t.Fatal(err)
		}
	}
	link(original)
	before := read()
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}
	link(other)
	after := read()
	if before.Cwd == after.Cwd || before.CommonDirFingerprint != first.CommonDirFingerprint || after.CommonDirFingerprint != replaced.CommonDirFingerprint {
		t.Fatalf("retargeted link: %+v -> %+v", before, after)
	}
}

func TestGitIdentityLinkedRelativeOrigin(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	checkout := filepath.Join(dir, "worktrees", "topic")
	for _, args := range [][]string{
		{"init", "-b", "main", source},
		{"-C", source, "config", "remote.origin.url", "../upstream.git"},
		{"-C", source, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-m", "initial"},
		{"-C", source, "worktree", "add", "-b", "topic", checkout},
	} {
		if _, err := git(t.Context(), dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	read := func(path string) proto.RepositoryIdentity {
		t.Helper()
		id, err := New(nil).GitIdentity(t.Context(), path)
		if err != nil || !id.CommonDirFingerprintSupported || id.CommonDirFingerprint == "" || id.Origin == "" {
			t.Fatalf("identity: %+v, %v", id, err)
		}
		return id
	}
	a, b := read(source), read(checkout)
	if a.Origin == b.Origin || a.CommonDir != b.CommonDir || a.CommonDirFingerprint != b.CommonDirFingerprint {
		t.Fatalf("linked identities: %+v, %+v", a, b)
	}
}

func TestGitIdentityAcrossWorktreesAndClones(t *testing.T) {
	f := newTestPullFixture(t)
	tree := filepath.Join(t.TempDir(), "outside-checkout")
	runTestGit(t, f.local, "worktree", "add", "-b", "identity-worker", tree)
	clone := filepath.Join(t.TempDir(), "another-checkout")
	runTestGit(t, f.local, "clone", filepath.Join(filepath.Dir(f.local), "remote.git"), clone)
	read := func(cwd string) proto.RepositoryIdentity {
		t.Helper()
		identity, err := f.svc.GitIdentity(context.Background(), cwd)
		if err != nil {
			t.Fatal(err)
		}
		if identity.Version != 1 || !identity.PathResolved || !identity.IsRepo || identity.CommonDirFingerprint == "" {
			t.Fatalf("identity response: %#v", identity)
		}
		return identity
	}
	main, worktree, otherClone := read(f.local), read(tree), read(clone)
	if main.CommonDirFingerprint != worktree.CommonDirFingerprint || main.CommonDir != worktree.CommonDir || main.Root == worktree.Root {
		t.Fatalf("worktree identity: %+v %+v", main, worktree)
	}
	if main.Origin == "" || main.Origin != otherClone.Origin || main.CommonDirFingerprint == otherClone.CommonDirFingerprint || main.CommonDir == otherClone.CommonDir {
		t.Fatalf("clone identity: %+v %+v", main, otherClone)
	}
	if main.Root != realPath(f.local) || worktree.Cwd != realPath(tree) {
		t.Fatalf("physical paths: %+v %+v", main, worktree)
	}
	if info, err := f.svc.GitIdentity(context.Background(), t.TempDir()); err != nil || info.IsRepo || !info.NonRepoVerified || info.Version != 1 {
		t.Fatalf("plain directory: %+v %v", info, err)
	}
	if status := runTestGit(t, f.local, "status", "--porcelain"); status != "" {
		t.Fatal(status)
	}
}

func TestGitIdentityResolvesSymlinkBeforeParent(t *testing.T) {
	f, outside, broken := newTestPullFixture(t), t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(outside, "child"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "child"), filepath.Join(f.local, "escape")); err != nil {
		t.Fatal(err)
	}
	if identity, err := f.svc.GitIdentity(t.Context(), f.local+"/escape/.."); err != nil || identity.Cwd != realPath(outside) || identity.IsRepo {
		t.Fatalf("link/.. identity: %+v %v", identity, err)
	}
	_ = os.WriteFile(filepath.Join(broken, ".git"), []byte("gitdir: /nonexistent/worktrees/wt1\n"), 0o600)
	for _, bad := range []string{filepath.Join(f.local, "missing"), broken} {
		if _, err := f.svc.GitIdentity(t.Context(), bad); err == nil {
			t.Fatalf("path %q returned a usable identity instead of error", bad)
		}
	}
}
