package filescan

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func putFiles(t *testing.T, root string, rels ...string) {
	t.Helper()
	for _, rel := range rels {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func gitEnv(t *testing.T) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Sample Dev")
	t.Setenv("GIT_AUTHOR_EMAIL", "dev@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Sample Dev")
	t.Setenv("GIT_COMMITTER_EMAIL", "dev@example.com")
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestWalkListsFilesBreadthFirstAndSkipsDirs(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.txt"), "a")
	writeFile(t, filepath.Join(root, "sub", "b.txt"), "b")
	writeFile(t, filepath.Join(root, "node_modules", "pkg", "index.js"), "x")
	writeFile(t, filepath.Join(root, ".git", "HEAD"), "ref")

	s := NewScanner("", nil)
	res := s.walkFiles(context.Background(), root, MaxFiles)
	if res.Source() != "walk" || res.Truncated() {
		t.Fatalf("unexpected result %+v", res)
	}
	if slices.Contains(res.Files(), "node_modules/pkg/index.js") || slices.Contains(res.Files(), ".git/HEAD") {
		t.Fatalf("skipped dirs were entered: %v", res.Files())
	}
	if !slices.Contains(res.Files(), "a.txt") || !slices.Contains(res.Files(), filepath.ToSlash(filepath.Join("sub", "b.txt"))) {
		t.Fatalf("missing expected files: %v", res.Files())
	}
}

func TestWalkAppliesGuardAndHomeLibrarySkip(t *testing.T) {
	home := t.TempDir()
	root := home
	writeFile(t, filepath.Join(root, "notes.txt"), "n")
	writeFile(t, filepath.Join(root, "Library", "Preferences", "p"), "p")
	writeFile(t, filepath.Join(root, "secret", "key.pem"), "k")

	s := NewScanner(home, func(p string) error {
		if filepath.Base(p) == "key.pem" {
			return os.ErrPermission
		}
		return nil
	})
	res := s.walkFiles(context.Background(), root, MaxFiles)
	if slices.Contains(res.Files(), "Library/Preferences/p") {
		t.Fatalf("~/Library should be skipped at top level: %v", res.Files())
	}
	if slices.Contains(res.Files(), "secret/key.pem") {
		t.Fatalf("guard refused file was listed: %v", res.Files())
	}
	if !slices.Contains(res.Files(), "notes.txt") {
		t.Fatalf("ordinary file missing: %v", res.Files())
	}
}

func TestWalkCapsAndTruncates(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 10; i++ {
		writeFile(t, filepath.Join(root, "f"+string(rune('a'+i))+".txt"), "x")
	}
	s := NewScanner("", nil)
	res := s.walkFiles(context.Background(), root, 3)
	if len(res.Files()) != 3 || !res.Truncated() {
		t.Fatalf("cap result files=%d truncated=%v", len(res.Files()), res.Truncated())
	}
}

func TestGitFilesNonRepoReturnsNil(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.txt"), "a")
	if res := NewScanner("", nil).gitFiles(context.Background(), root, MaxFiles); res != nil {
		t.Fatalf("non-repo should yield nil git result, got %+v", res)
	}
}

func TestFindFilesInRepo(t *testing.T) {
	gitEnv(t)
	root := t.TempDir()
	s := NewScanner(root, nil)
	repo := filepath.Join(root, "repo")
	putFiles(t, repo, "main.go", "src/app/App.tsx", "src/util.ts", "gone.txt", "notes/todo.md", ".gitignore")
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("node_modules/\n*.log\ndist/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "init", "--initial-branch=main", repo)
	runGit(t, repo, "add", "--", ".")
	runGit(t, repo, "commit", "-m", "Add sample files")
	// after the commit: an untracked file, ignored ones, a tracked file deleted from disk
	putFiles(t, repo, "src/new.ts", "node_modules/pkg/index.js", "debug.log", "dist/out.js")
	if err := os.Remove(filepath.Join(repo, "gone.txt")); err != nil {
		t.Fatal(err)
	}

	res := s.List(context.Background(), repo, MaxFiles)
	want := []string{".gitignore", "main.go", "notes/todo.md", "src/app/App.tsx", "src/new.ts", "src/util.ts"}
	got := slices.Clone(res.Files())
	slices.Sort(got)
	if res.Source() != "git" || !slices.Equal(got, want) || res.Truncated() {
		t.Fatalf("repo list = %+v, want %v", res, want)
	}

	// A subdirectory of the work tree lists its own files, relative to it.
	sub := s.List(context.Background(), filepath.Join(repo, "src"), MaxFiles)
	got = slices.Clone(sub.Files())
	slices.Sort(got)
	if sub.Source() != "git" || !slices.Equal(got, []string{"app/App.tsx", "new.ts", "util.ts"}) {
		t.Fatalf("subdir list = %+v", sub)
	}
}

func TestFindFilesKeepsEmptyGitResult(t *testing.T) {
	gitEnv(t)
	root := t.TempDir()
	s := NewScanner(root, nil)
	repo := filepath.Join(root, "repo")
	putFiles(t, repo, "generated/bundle.js")
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("generated/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "init", "--initial-branch=main", repo)

	res := s.List(context.Background(), filepath.Join(repo, "generated"), MaxFiles)
	if res.Source() != "git" || len(res.Files()) != 0 || res.Truncated() {
		t.Fatalf("ignored directory = %+v, want an empty Git result", res)
	}
}

func TestFindFilesWalksWhatIsNotARepo(t *testing.T) {
	root := t.TempDir()
	s := NewScanner(root, nil)
	dir := filepath.Join(root, "plain")
	putFiles(t, dir, "top.txt", "a/mid.txt", "a/b/deep.txt", "node_modules/pkg/x.js", ".git/config", ".cache/blob", "__pycache__/m.pyc", "Z.md")
	if err := os.Symlink(filepath.Join(dir, "a"), filepath.Join(dir, "link")); err != nil {
		t.Skip("symlinks unavailable:", err)
	}

	res := s.List(context.Background(), dir, MaxFiles)
	if res.Source() != "walk" || res.Truncated() {
		t.Fatalf("walk = %+v", res)
	}
	// breadth first: shallow files before deeper ones; skipped folders and the folder link are not entered
	want := []string{"Z.md", "link", "top.txt", "a/mid.txt", "a/b/deep.txt"}
	if !slices.Equal(res.Files(), want) {
		t.Fatalf("walk files = %v, want %v", res.Files(), want)
	}
}

func TestFindFilesCaps(t *testing.T) {
	root := t.TempDir()
	s := NewScanner(root, nil)
	putFiles(t, root, "plain/1.txt", "plain/2.txt", "plain/sub/3.txt", "plain/sub/4.txt")
	res := s.List(context.Background(), filepath.Join(root, "plain"), 3)
	if !res.Truncated() || len(res.Files()) != 3 || res.Files()[2] != "sub/3.txt" && res.Files()[2] != "2.txt" {
		t.Fatalf("walk cap = %+v", res)
	}
	if res.Files()[0] != "1.txt" || res.Files()[1] != "2.txt" {
		t.Fatalf("the shallow files come first: %v", res.Files())
	}

	gitEnv(t)
	repo := filepath.Join(root, "repo")
	putFiles(t, repo, "a.txt", "b.txt", "c.txt", "d.txt")
	runGit(t, root, "init", "--initial-branch=main", repo)
	res = s.List(context.Background(), repo, 2)
	if res.Source() != "git" || !res.Truncated() || len(res.Files()) != 2 {
		t.Fatalf("git cap = %+v", res)
	}
	res = s.List(context.Background(), repo, MaxFiles)
	if len(res.Files()) != 4 || res.Truncated() {
		t.Fatalf("uncapped = %+v", res)
	}
}
