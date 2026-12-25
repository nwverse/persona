package secgate_test

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/secgate"
	"pgregory.net/rapid"
)

// rapidPageTree is a computer with pages of two Claude sessions, two Codex threads and two Antigravity conversations, files
// that are no page beside them, links in and out, and names that look like a way up. Every file says where it is, so a read
// gives away what was opened.
type rapidPageTree struct {
	root       string
	transcript string
	codex, agy string
	small      []string // the files a page may be, by their place below root
}

const (
	rapidThread = "01a20000-0000-7000-8000-000000000001"
	rapidMain   = "01a20000-0000-7000-8000-000000000002"
	rapidOther  = "01a20000-0000-7000-8000-000000000003"
)

func newRapidPageTree(t *testing.T) rapidPageTree {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tree := rapidPageTree{root: root, transcript: filepath.Join(root, "projects", "demo", "one.jsonl"), codex: filepath.Join(root, "codex"), agy: filepath.Join(root, "agy")}
	claude, day := filepath.Join("projects", "demo"), filepath.Join("codex", "visualizations", "2026", "12", "24")
	write := func(size int, places ...string) {
		for _, place := range places {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(root, place)), 0o755); err != nil {
				t.Fatal(err)
			}
			body := []byte(place + "\n" + strings.Repeat("x", size))
			if err := os.WriteFile(filepath.Join(root, place), body, 0o600); err != nil {
				t.Fatal(err)
			}
			if size == 0 {
				tree.small = append(tree.small, place)
			}
		}
	}
	for _, folder := range []string{filepath.Join(claude, "one", "visualizations"), filepath.Join(claude, "two", "visualizations"), filepath.Join("agy", "brain", "one"),
		filepath.Join("agy", "brain", "two"), filepath.Join(day, rapidThread), filepath.Join(day, rapidMain), filepath.Join(day, rapidOther)} {
		write(0, filepath.Join(folder, "a.html"), filepath.Join(folder, "b.svg"), filepath.Join(folder, "deep", "c.htm"), filepath.Join(folder, "%2e%2e", "d.html"),
			filepath.Join(folder, "．．", "e.html"), filepath.Join(folder, "延 é.html"), filepath.Join(folder, "secret.txt"), filepath.Join(folder, "...", "f.html"))
		write(secgate.MaxBytes, filepath.Join(folder, "big.html"))
	}
	write(0, "a.html", filepath.Join(claude, "a.html"), filepath.Join("codex", "a.html"))
	for link, to := range map[string]string{ // into the folder, out of it, to a whole folder, and the folder itself by another way
		filepath.Join(claude, "one", "visualizations", "in.html"):   "a.html",
		filepath.Join(claude, "one", "visualizations", "out.html"):  filepath.Join(root, "a.html"),
		filepath.Join(claude, "one", "visualizations", "text.html"): "secret.txt",
		filepath.Join(claude, "one", "visualizations", "away"):      filepath.Join(root, claude, "two", "visualizations"),
		filepath.Join(day, rapidThread, "out.html"):                 filepath.Join(root, day, rapidOther, "a.html"),
		filepath.Join(day, rapidThread, "away"):                     filepath.Join(root, day, rapidOther),
		filepath.Join("agy", "brain", "one", "away"):                filepath.Join(root, "agy", "brain", "two"),
		"home": root,
	} {
		if err := os.Symlink(to, filepath.Join(root, link)); err != nil {
			t.Skip("no symbolic links here: ", err)
		}
	}
	return tree
}

// path is a way of writing a path: from a folder or a file of the tree, on through names, ways up and nothings.
func (r rapidPageTree) path(t *rapid.T) string {
	starts := []string{r.root, filepath.Join(r.root, "projects", "demo", "one", "visualizations"), filepath.Join(r.root, "codex", "visualizations", "2026", "12", "24", rapidThread),
		filepath.Join(r.root, "codex", "visualizations", "2026", "12", "24", rapidMain), filepath.Join(r.root, "agy", "brain", "one"), filepath.Join(r.root, "home"), "", ".", "/"}
	written := rapid.SampledFrom(starts).Draw(t, "from")
	if rapid.Bool().Draw(t, "from a file") {
		written = filepath.Join(r.root, rapid.SampledFrom(r.small).Draw(t, "file"))
	}
	steps := rapid.SliceOfN(rapid.SampledFrom([]string{"..", "..", ".", "", "a.html", "b.svg", "deep", "c.htm", "%2e%2e", "．．", "...", "延 é.html", "secret.txt", "big.html", "in.html",
		"out.html", "text.html", "away", "home", "one", "two", "visualizations", "projects", "demo", "codex", "agy", "brain", rapidThread, rapidOther, "a.html/", "A.HTML", "a.html ", `..\a.html`}), 0, 7)
	for _, step := range steps.Draw(t, "steps") {
		written += rapid.SampledFrom([]string{"/", "/", "//", "/./"}).Draw(t, "slash") + step
	}
	return written
}

// However a path is written: what is served is a small page in the reader's own folder, never a file beside or above it,
// another session's, a link's far end outside, one that is no page, or more than the limit; the same path reads the same
// again; and a page of the folder is served by any plain way of writing it.
func TestRapidPagesAreServedFromTheirOwnFolderOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the tree has names Windows does not keep")
	}
	tree := newRapidPageTree(t)
	claude := filepath.Join("projects", "demo", "one", "visualizations")
	day := filepath.Join("codex", "visualizations", "2026", "12", "24")
	readers := []struct {
		name    string
		read    func(string) (string, error)
		folders []string
		page    func(place string) bool // may a file at this place below its folder be a page
	}{
		{"Claude", func(p string) (string, error) { return secgate.ReadClaude(tree.transcript, "one", p) }, []string{claude}, secgate.HasAllowedExt},
		{"Antigravity", func(p string) (string, error) { return secgate.ReadAgyBrain(tree.agy, "one", p) }, []string{filepath.Join("agy", "brain", "one")}, secgate.HasAllowedExt},
		// Codex's own folder is flat and holds nothing but what it draws: any file in it, none below it.
		{"Codex", func(p string) (string, error) { return secgate.ReadCodex(tree.codex, rapidThread, rapidMain, p, nil) },
			[]string{filepath.Join(day, rapidThread), filepath.Join(day, rapidMain)}, func(place string) bool { return filepath.Base(place) == place }},
	}
	rapid.Check(t, func(t *rapid.T) {
		written := tree.path(t)
		for _, r := range readers {
			got, err := r.read(written)
			if again, err2 := r.read(written); again != got || (err2 == nil) != (err == nil) {
				t.Fatalf("%s: %q reads differently a second time", r.name, written)
			}
			if err == nil {
				place, _, _ := strings.Cut(got, "\n")
				own := slices.ContainsFunc(r.folders, func(folder string) bool {
					rel, inside := strings.CutPrefix(place, folder+string(filepath.Separator))
					return inside && r.page(rel)
				})
				if !own || len(got) > secgate.MaxBytes {
					t.Fatalf("%s: %q gave %q", r.name, written, place)
				}
				continue
			}
			if got != "" {
				t.Fatalf("%s: %q is refused with %d bytes", r.name, written, len(got))
			}
			for _, folder := range r.folders {
				for _, file := range []string{"a.html", "b.svg"} {
					if written == filepath.Join(tree.root, folder, file) || written == filepath.Join(tree.root, folder)+"//"+file {
						t.Fatalf("%s: its own page %q is refused: %v", r.name, written, err)
					}
				}
			}
		}
	})
}
