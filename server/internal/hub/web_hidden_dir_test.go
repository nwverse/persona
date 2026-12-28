package hub

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWebAppBlocksFilesInsideHiddenDirectories(t *testing.T) {
	dir := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(dir, "assets", ".hidden"), 0o755))
	must(os.MkdirAll(filepath.Join(dir, ".git"), 0o755))
	must(os.MkdirAll(filepath.Join(dir, ".hidden", "nested"), 0o755))
	must(os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html>app</html>"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "assets", "ok.js"), []byte("console.log(1)"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "assets", ".hidden", "secret.js"), []byte("secret-asset"), 0o644))
	must(os.WriteFile(filepath.Join(dir, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o644))
	must(os.WriteFile(filepath.Join(dir, ".hidden", "nested", "token.txt"), []byte("secret-token"), 0o644))

	h := webApp(dir)
	get := func(p string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, p, nil))
		return w
	}

	if w := get("/assets/ok.js"); w.Code != http.StatusOK || w.Body.String() != "console.log(1)" {
		t.Fatalf("normal asset: %d %q", w.Code, w.Body.String())
	}

	for _, p := range []string{"/.git/HEAD", "/.hidden/nested/token.txt"} {
		w := get(p)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "<html>app</html>") {
			t.Fatalf("%s: got %d %q, want SPA index fallback", p, w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "refs/heads") || strings.Contains(w.Body.String(), "secret-token") {
			t.Fatalf("%s leaked hidden directory content: %q", p, w.Body.String())
		}
	}

	if w := get("/assets/.hidden/secret.js"); w.Code != http.StatusNotFound {
		t.Fatalf("/assets/.hidden/secret.js: got %d %q, want 404", w.Code, w.Body.String())
	}
}
