package gitops

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/workspace"
	"github.com/nwverse/persona/server/internal/proto"
)

// gitBlobEnv gives a test its own cache folder and git identity, and answers a folder for its repository.
func gitBlobEnv(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the user cache folder is LocalAppData on Windows")
	}
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	home := testGitEnv(t)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	if _, err := os.UserCacheDir(); err != nil {
		t.Fatal(err)
	}
	return t.TempDir()
}

func TestGitBlobWritesEachVersionForComparing(t *testing.T) {
	base := gitBlobEnv(t)
	repo := filepath.Join(base, "repo")
	if err := os.MkdirAll(filepath.Join(repo, "docs"), 0o700); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, base, "init", "--initial-branch=main", repo)
	v1 := append([]byte("%PDF-1.4 one\x00\xff"), bytes.Repeat([]byte{7}, 100)...)
	if err := os.WriteFile(filepath.Join(repo, "docs", "spec.pdf"), v1, 0o600); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, repo, "add", ".")
	runTestGit(t, repo, "commit", "-m", "one")
	first := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "HEAD"))
	v2 := []byte("%PDF-1.4 two\x00\xfe")
	if err := os.WriteFile(filepath.Join(repo, "docs", "spec.pdf"), v2, 0o600); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, repo, "commit", "-am", "two")
	second := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "HEAD"))
	v3 := []byte("%PDF-1.4 staged")
	if err := os.WriteFile(filepath.Join(repo, "docs", "spec.pdf"), v3, 0o600); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, repo, "add", ".")

	svc := New(newTestDeps(base))
	read := func(rev string, want []byte) {
		t.Helper()
		b, err := svc.GitBlob(context.Background(), proto.GitBlobRequest{Cwd: filepath.Join(repo, "docs"), Path: "docs/spec.pdf", Rev: rev})
		if err != nil {
			t.Fatalf("%s: %v", rev, err)
		}
		got, _ := os.ReadFile(b.Path)
		if !bytes.Equal(got, want) || b.Size != int64(len(want)) || filepath.Ext(b.Path) != ".pdf" {
			t.Fatalf("%s: %q (%s)", rev, got, b.Path)
		}
	}
	read("HEAD", v2)
	read("INDEX", v3)
	read(first[:12], v1)
	read(second+"^", v1)
	read("HEAD", v2) // from the cache this time

	if b, err := svc.GitBlob(context.Background(), proto.GitBlobRequest{Cwd: repo, Path: "docs/new.pdf", Rev: "HEAD"}); err != nil || !b.Missing {
		t.Fatalf("missing file = %+v, %v", b, err)
	}
	for _, bad := range []proto.GitBlobRequest{
		{Cwd: repo, Path: "docs/spec.pdf", Rev: "--output=/tmp/x"},
		{Cwd: repo, Path: "docs/spec.pdf", Rev: "main~1"},
		{Cwd: repo, Path: "../etc/passwd", Rev: "HEAD"},
		{Cwd: repo, Path: "-x", Rev: "HEAD"},
	} {
		if _, err := svc.GitBlob(context.Background(), bad); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
}

func TestGitBlobSameVersionAtOnce(t *testing.T) {
	base := gitBlobEnv(t)
	repo := filepath.Join(base, "repo")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, base, "init", "--initial-branch=main", repo)
	want := make([]byte, 4<<20) // big enough that writing it overlaps the other requests'
	rand.Read(want)
	if err := os.WriteFile(filepath.Join(repo, "deck.pdf"), want, 0o600); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, repo, "add", ".")
	runTestGit(t, repo, "commit", "-m", "deck")
	cache, err := localpath.PrivateCacheDir("blobs")
	if err != nil {
		t.Fatal(err)
	}
	svc := New(newTestDeps(base))
	// fetch asks for the version and answers the revision a download of the copy it got is pinned to
	fetch := func() (string, error) {
		b, err := svc.GitBlob(context.Background(), proto.GitBlobRequest{Cwd: repo, Path: "deck.pdf", Rev: "HEAD"})
		if err != nil {
			return "", err
		}
		st, err := os.Stat(b.Path)
		if err != nil {
			return "", err
		}
		if got, err := os.ReadFile(b.Path); err != nil || !bytes.Equal(got, want) || b.Size != int64(len(want)) {
			return "", fmt.Errorf("read %d of %d bytes (%v)", len(got), len(want), err)
		}
		return workspace.FileRevision(st), nil
	}
	const at = 16
	for round := range 3 {
		os.RemoveAll(cache) // every request misses the cache
		if _, err := localpath.PrivateCacheDir("blobs"); err != nil {
			t.Fatal(err)
		}
		errs := make([]error, at)
		revs := make([]string, at)
		var wg sync.WaitGroup
		for i := range at {
			wg.Add(1)
			go func() {
				defer wg.Done()
				revs[i], errs[i] = fetch()
			}()
		}
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("round %d, request %d: %v", round, i, err)
			}
		}
		ents, _ := os.ReadDir(cache)
		if len(ents) != 1 {
			t.Fatalf("round %d: cache holds %v", round, ents)
		}
		info, _ := ents[0].Info()
		for i, rev := range revs {
			if rev != workspace.FileRevision(info) {
				t.Fatalf("round %d: the copy request %d got was replaced after it was handed out", round, i)
			}
		}
	}
}
