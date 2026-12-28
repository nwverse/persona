package httpauth

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAdminPageBlocksFilesInsideHiddenDirectories(t *testing.T) {
	dir := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(dir, "admin", "assets", ".hidden"), 0o755))
	must(os.MkdirAll(filepath.Join(dir, "admin", ".git"), 0o755))
	must(os.MkdirAll(filepath.Join(dir, ".hidden"), 0o755))
	must(os.WriteFile(filepath.Join(dir, "admin", "index.html"), []byte("<html>admin</html>"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "admin", "assets", "ok.js"), []byte("console.log(2)"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "admin", "assets", ".hidden", "secret.js"), []byte("secret-admin-asset"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "admin", ".git", "config"), []byte("[core]\nsecret=1\n"), 0o644))
	must(os.WriteFile(filepath.Join(dir, ".hidden", "leak.txt"), []byte("secret-root-leak"), 0o644))

	h := AdminPage(dir, nil)
	get := func(p string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, p, nil))
		return w
	}

	if w := get("/admin/assets/ok.js"); w.Code != http.StatusOK || w.Body.String() != "console.log(2)" {
		t.Fatalf("normal admin asset: %d %q", w.Code, w.Body.String())
	}

	for _, p := range []string{"/admin/.git/config", "/.hidden/leak.txt"} {
		w := get(p)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "<html>admin</html>") {
			t.Fatalf("%s: got %d %q, want admin index fallback", p, w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "secret") {
			t.Fatalf("%s leaked hidden directory content: %q", p, w.Body.String())
		}
	}

	if w := get("/admin/assets/.hidden/secret.js"); w.Code != http.StatusNotFound {
		t.Fatalf("/admin/assets/.hidden/secret.js: got %d %q, want 404", w.Code, w.Body.String())
	}
}
