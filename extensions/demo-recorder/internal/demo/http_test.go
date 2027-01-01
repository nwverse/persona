package demo

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestServedLinksToHiddenFiles(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, ".env"), []byte("HIDDEN"), 0o600)
	os.WriteFile(filepath.Join(dir, "ok.txt"), []byte("ok"), 0o600)
	os.Symlink(".env", filepath.Join(dir, "link-hidden"))
	os.Symlink("ok.txt", filepath.Join(dir, "link-in"))
	base, stop, err := serveDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	for path, want := range map[string]int{"/link-hidden": 404, "/link-in": 200} {
		r, err := http.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != want {
			t.Errorf("%s: %d", path, r.StatusCode)
		}
	}
}
