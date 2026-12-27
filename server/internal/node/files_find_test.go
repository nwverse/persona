package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func resetFinds(t *testing.T) {
	t.Helper()
	finds.Reset()
	was := finds.TTL
	finds.TTL = 0 // each test lists afresh unless it sets its own
	t.Cleanup(func() {
		finds.TTL = was
		finds.Reset()
	})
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

func TestFindFilesGuard(t *testing.T) {
	resetFinds(t)
	home := t.TempDir()
	n := &Node{home: home}
	putFiles(t, home, "proj/ok.txt", "proj/id_rsa", "proj/keys/id_ed25519", ".ssh/config", ".aws/credentials", ".netrc", "doc.md")

	res, err := n.findFiles(context.Background(), home, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range res.Files {
		if strings.Contains(f, "id_rsa") || strings.Contains(f, "id_ed25519") || strings.HasPrefix(f, ".ssh/") || strings.HasPrefix(f, ".aws/") || f == ".netrc" {
			t.Errorf("%q is off limits and was listed", f)
		}
	}
	if !slices.Contains(res.Files, "proj/ok.txt") || !slices.Contains(res.Files, "doc.md") {
		t.Fatalf("ordinary files missing: %v", res.Files)
	}

	// the folders the guard refuses whole, and what is not a folder
	if _, err := n.findFiles(context.Background(), filepath.Join(home, ".ssh"), 0); err == nil {
		t.Error("a secrets folder was listed")
	}
	if _, err := n.findFiles(context.Background(), "/Users/x/Library/Mobile Documents/com~apple~CloudDocs", 0); err == nil || !strings.Contains(err.Error(), "iCloud") {
		t.Errorf("iCloud: %v", err)
	}
	if _, err := n.findFiles(context.Background(), filepath.Join(home, "doc.md"), 0); err == nil {
		t.Error("a file was listed as a folder")
	}
	if _, err := n.findFiles(context.Background(), filepath.Join(home, "missing"), 0); err == nil {
		t.Error("a missing folder was listed")
	}
	if _, err := n.findFiles(context.Background(), "", 0); err == nil {
		t.Error("an empty path was listed")
	}
	// a link into a secrets folder is refused before it is looked at
	if err := os.Symlink(filepath.Join(home, ".ssh"), filepath.Join(home, "sneak")); err == nil {
		if _, err := n.findFiles(context.Background(), filepath.Join(home, "sneak"), 0); err == nil {
			t.Error("a link to a secrets folder was listed")
		}
	}
}

func TestFindFilesCachesBriefly(t *testing.T) {
	resetFinds(t)
	finds.TTL = time.Hour
	root := t.TempDir()
	n := &Node{home: root}
	dir := filepath.Join(root, "d")
	putFiles(t, dir, "one.txt")
	first, err := n.findFiles(context.Background(), dir, 0)
	if err != nil || len(first.Files) != 1 {
		t.Fatalf("first = %+v, %v", first, err)
	}
	putFiles(t, dir, "two.txt")
	again, _ := n.findFiles(context.Background(), dir, 0)
	if len(again.Files) != 1 {
		t.Fatalf("a list inside its TTL is reused: %v", again.Files)
	}
	// a caller must not be able to change what the cache holds
	again.Files[0] = "changed"
	third, _ := n.findFiles(context.Background(), dir, 0)
	if third.Files[0] != "one.txt" {
		t.Fatalf("cache was changed through a result: %v", third.Files)
	}
	finds.TTL = 0
	fresh, _ := n.findFiles(context.Background(), dir, 0)
	if len(fresh.Files) != 2 {
		t.Fatalf("past its TTL the directory is listed again: %v", fresh.Files)
	}
}

func TestFindFilesAsRPC(t *testing.T) {
	resetFinds(t)
	root := t.TempDir()
	n := &Node{home: root, state: newState()}
	putFiles(t, root, "w/a.txt", "w/b/c.txt")
	params, _ := json.Marshal(map[string]any{"cwd": "~/w", "limit": 10})
	out, err := n.handle(context.Background(), "fs.find", params)
	if err != nil {
		t.Fatal(err)
	}
	res, ok := out.(*FindResult)
	if !ok || !slices.Equal(res.Files, []string{"a.txt", "b/c.txt"}) {
		t.Fatalf("fs.find = %#v", out)
	}
}
