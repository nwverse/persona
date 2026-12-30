//go:build darwin || linux

package writeboundary

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"unicode/utf8"

	"pgregory.net/rapid"
)

// rapidCanonicalTempDir returns a temporary directory with symbolic links in its ancestors
// already resolved, so paths built beneath it are canonical on both macOS and Linux.
func rapidCanonicalTempDir(t *testing.T) string {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("resolve temporary directory: %v", err)
	}
	return base
}

func rapidMustMkdirAll(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
}

func rapidMustWriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func rapidMustSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink %s -> %s: %v", link, target, err)
	}
}

func rapidOracleExpandHome(home, path string) string {
	if path == "~" {
		return home
	}
	if rest, ok := strings.CutPrefix(path, "~/"); ok && filepath.IsAbs(home) {
		return home + string(filepath.Separator) + rest
	}
	return path
}

func rapidOracleAbsoluteFrom(cwd, path string) string {
	if filepath.IsAbs(path) || !filepath.IsAbs(cwd) || filepath.VolumeName(path) != "" {
		return path
	}
	return cwd + string(filepath.Separator) + path
}

// rapidOracleResolve is an independent reference implementation of the write-boundary path
// contract: it follows existing symlinks and dangling links in component order before applying
// dot segments, refuses missing-component parent climbs, non-directory parents, symlink loops and
// unreadable entries.
func rapidOracleResolve(path string) (string, bool) {
	if !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
		return "", false
	}
	const maxSymlinks = 40
	current := string(filepath.Separator)
	pending := strings.Split(path, string(filepath.Separator))
	hops := 0
	for len(pending) > 0 {
		part := pending[0]
		pending = pending[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			current = filepath.Dir(current)
			continue
		}
		next := filepath.Join(current, part)
		info, err := os.Lstat(next)
		if errors.Is(err, fs.ErrNotExist) {
			if slices.Contains(pending, "..") {
				return "", false
			}
			return filepath.Join(append([]string{next}, pending...)...), true
		}
		if err != nil {
			return "", false
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			if !info.IsDir() && len(pending) > 0 {
				return "", false
			}
			current = next
			continue
		}
		target, err := os.Readlink(next)
		hops++
		if err != nil || hops > maxSymlinks {
			return "", false
		}
		if filepath.IsAbs(target) {
			current = string(filepath.Separator)
		}
		pending = append(strings.Split(target, string(filepath.Separator)), pending...)
	}
	return current, true
}

func rapidOracleSafeWriteInode(path string) bool {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if err != nil || info.IsDir() {
		return err == nil
	}
	if !info.Mode().IsRegular() {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Nlink == 1
}

func rapidOracleContained(root, real string, allowRoot bool) bool {
	rel, err := filepath.Rel(root, real)
	if err != nil {
		return false
	}
	if rel == "." {
		return allowRoot
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// rapidOracleCanonicalRoots resolves configured roots against home and drops unresolvable
// entries, volume roots, non-directories and duplicates.
func rapidOracleCanonicalRoots(home string, roots []string) []string {
	var canonical []string
	for _, root := range roots {
		root = rapidOracleExpandHome(home, root)
		real, ok := rapidOracleResolve(root)
		if !ok || filepath.Dir(real) == real {
			continue
		}
		info, err := os.Stat(real)
		if !errors.Is(err, fs.ErrNotExist) && !(err == nil && info.IsDir()) {
			continue
		}
		if !slices.Contains(canonical, real) {
			canonical = append(canonical, real)
		}
	}
	return canonical
}

func rapidOracleCheckPaths(home string, canonicalRoots []string, cwd string, paths []string) bool {
	if len(paths) == 0 {
		return false
	}
	for _, path := range paths {
		path = rapidOracleExpandHome(home, path)
		if path == "" {
			return false
		}
		path = rapidOracleAbsoluteFrom(cwd, path)
		real, ok := rapidOracleResolve(path)
		if !ok || !rapidOracleSafeWriteInode(real) {
			return false
		}
		contained := false
		for _, root := range canonicalRoots {
			if rapidOracleContained(root, real, false) {
				contained = true
				break
			}
		}
		if !contained {
			return false
		}
	}
	return true
}

func rapidRequireBranchHits(t *testing.T, hits map[string]int, names []string) {
	t.Helper()
	var missing []string
	for _, name := range names {
		if hits[name] == 0 {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("rapid generator branches never executed: %v (all hits: %v)", missing, hits)
	}
}

var rapidMessySeparators = []string{"/", "//", "/./", "/.//"}

func rapidMessyJoin(t *rapid.T, parts ...string) string {
	var b strings.Builder
	for i, part := range parts {
		if i > 0 {
			b.WriteString(rapid.SampledFrom(rapidMessySeparators).Draw(t, "sep"))
		}
		b.WriteString(part)
	}
	return b.String()
}

func rapidMessyAbs(t *rapid.T, prefix string, parts ...string) string {
	all := make([]string, 0, len(parts)+1)
	all = append(all, strings.TrimRight(prefix, string(filepath.Separator)))
	all = append(all, parts...)
	return rapidMessyJoin(t, all...)
}

type rapidPathFixture struct {
	base, home, root, root2, outside string
}

func rapidNewPathFixture(t *testing.T) rapidPathFixture {
	t.Helper()
	base := rapidCanonicalTempDir(t)
	f := rapidPathFixture{
		base:    base,
		home:    filepath.Join(base, "home"),
		root:    filepath.Join(base, "root"),
		root2:   filepath.Join(base, "root2"),
		outside: filepath.Join(base, "outside"),
	}
	for _, dir := range []string{
		filepath.Join(f.root, "a", "b"),
		filepath.Join(f.root, "deep"),
		f.root2,
		f.outside,
		filepath.Join(f.outside, "existing"),
		filepath.Join(f.home, ".ssh"),
		filepath.Join(f.home, ".aws"),
		filepath.Join(base, "existing"),
	} {
		rapidMustMkdirAll(t, dir)
	}
	rapidMustWriteFile(t, filepath.Join(f.root, "existing.txt"), "inside")
	rapidMustWriteFile(t, filepath.Join(f.root, "a", "b", "notes.md"), "inside")
	rapidMustWriteFile(t, filepath.Join(f.root2, "trap.txt"), "sibling")
	rapidMustWriteFile(t, filepath.Join(f.outside, "notes.md"), "outside")
	rapidMustWriteFile(t, filepath.Join(f.outside, "existing", "file.txt"), "outside")
	rapidMustWriteFile(t, filepath.Join(base, "existing", "notes.md"), "lexical-trap-target")
	rapidMustWriteFile(t, filepath.Join(f.home, ".ssh", "id_rsa"), "private-key")
	rapidMustWriteFile(t, filepath.Join(f.home, ".aws", "credentials"), "aws-secret")
	links := map[string]string{
		filepath.Join(f.root, "a", "escape"):        f.outside,
		filepath.Join(f.root, "deep", "escape-rel"): filepath.Join("..", "..", "outside"),
		filepath.Join(f.root, "a", "escape-trap"):   f.outside,
		filepath.Join(f.root, "dangling-in"):        filepath.Join(f.root, "later", "file.txt"),
		filepath.Join(f.root, "dangling-out"):       filepath.Join(f.outside, "later", "file.txt"),
		filepath.Join(f.root, "loop"):               "loop",
		filepath.Join(f.root, "la"):                 "lb",
		filepath.Join(f.root, "lb"):                 "la",
		filepath.Join(f.root, "cred"):               filepath.Join(f.home, ".ssh"),
		filepath.Join(f.root, "cred-aws"):           filepath.Join(f.home, ".aws"),
		filepath.Join(f.root, "alias"):              filepath.Join(f.root, "a"),
		filepath.Join(f.root, "link-in-file"):       filepath.Join(f.root, "existing.txt"),
		filepath.Join(f.root, "link-out-file"):      filepath.Join(f.outside, "notes.md"),
	}
	for link, target := range links {
		rapidMustSymlink(t, target, link)
	}
	if err := os.Link(filepath.Join(f.home, ".ssh", "id_rsa"), filepath.Join(f.root, "cred-hardlink")); err != nil {
		t.Fatalf("create credential hardlink: %v", err)
	}
	return f
}

type rapidPathCase struct {
	name  string
	cwd   func(*rapid.T) string
	path  func(*rapid.T) string
	allow bool
}

func rapidPathCases(f rapidPathFixture) []rapidPathCase {
	return []rapidPathCase{
		{name: "inside-plain", path: func(t *rapid.T) string {
			return rapidMessyAbs(t, f.root, "a", "b", "notes.md")
		}, allow: true},
		{name: "inside-missing", path: func(t *rapid.T) string {
			return rapidMessyAbs(t, f.root, "missing", "file.txt")
		}, allow: true},
		{name: "inside-dotdot", path: func(t *rapid.T) string {
			return rapidMessyAbs(t, f.root, "a", "b", "..", "..", "existing.txt")
		}, allow: true},
		{name: "inside-dot-and-duplicate-slashes", path: func(t *rapid.T) string {
			return rapidMessyAbs(t, f.root, ".", "a", ".", "b", "..", "notes.md")
		}, allow: true},
		{name: "inside-symlink-dir", path: func(t *rapid.T) string {
			return rapidMessyAbs(t, f.root, "alias", "b", "notes.md")
		}, allow: true},
		{name: "inside-symlink-dir-itself", path: func(t *rapid.T) string {
			return rapidMessyAbs(t, f.root, "alias")
		}, allow: true},
		{name: "inside-symlink-file", path: func(t *rapid.T) string {
			return rapidMessyAbs(t, f.root, "link-in-file")
		}, allow: true},
		{name: "dangling-inside", path: func(t *rapid.T) string {
			if rapid.Bool().Draw(t, "child") {
				return rapidMessyAbs(t, f.root, "dangling-in")
			}
			return rapidMessyAbs(t, f.root, "dangling-in", "child")
		}, allow: true},
		{name: "dotdot-into-root", path: func(t *rapid.T) string {
			return rapidMessyAbs(t, f.outside, "..", "root", "existing.txt")
		}, allow: true},
		{name: "relative-inside-cwd", cwd: func(t *rapid.T) string {
			return f.root
		}, path: func(t *rapid.T) string {
			return rapidMessyJoin(t, "a", "b", "notes.md")
		}, allow: true},
		{name: "relative-outside-to-root", cwd: func(t *rapid.T) string {
			return f.outside
		}, path: func(t *rapid.T) string {
			return rapidMessyJoin(t, "..", "root", "existing.txt")
		}, allow: true},
		{name: "outside-plain", path: func(t *rapid.T) string {
			return rapidMessyAbs(t, f.outside, "notes.md")
		}},
		{name: "outside-lexical-trap", path: func(t *rapid.T) string {
			return rapidMessyAbs(t, f.base, "existing", "notes.md")
		}},
		{name: "sibling-prefix-trap", path: func(t *rapid.T) string {
			return rapidMessyAbs(t, f.root2, "trap.txt")
		}},
		{name: "sibling-prefix-via-dotdot", path: func(t *rapid.T) string {
			return rapidMessyAbs(t, f.root, "..", "root2", "trap.txt")
		}},
		{name: "symlink-escape-nested", path: func(t *rapid.T) string {
			return rapidMessyAbs(t, f.root, "a", "escape", "notes.md")
		}},
		{name: "symlink-escape-relative", path: func(t *rapid.T) string {
			return rapidMessyAbs(t, f.root, "deep", "escape-rel", "notes.md")
		}},
		{name: "symlink-escape-before-dotdot", path: func(t *rapid.T) string {
			// Lexically this cleans to root/a/existing/notes.md inside the root, but the symlink
			// resolves first and the written file is base/existing/notes.md outside the root.
			return rapidMessyAbs(t, f.root, "a", "escape-trap", "..", "existing", "notes.md")
		}},
		{name: "dangling-outside", path: func(t *rapid.T) string {
			if rapid.Bool().Draw(t, "child") {
				return rapidMessyAbs(t, f.root, "dangling-out")
			}
			return rapidMessyAbs(t, f.root, "dangling-out", "child")
		}},
		{name: "symlink-outside-file", path: func(t *rapid.T) string {
			return rapidMessyAbs(t, f.root, "link-out-file")
		}},
		{name: "symlink-loop-self", path: func(t *rapid.T) string {
			return rapidMessyAbs(t, f.root, "loop")
		}},
		{name: "symlink-loop-with-dotdot", path: func(t *rapid.T) string {
			return rapidMessyAbs(t, f.root, "loop", "..", "existing.txt")
		}},
		{name: "symlink-loop-mutual", path: func(t *rapid.T) string {
			return rapidMessyAbs(t, f.root, rapid.SampledFrom([]string{"la", "lb"}).Draw(t, "loop_name"))
		}},
		{name: "missing-then-dotdot", path: func(t *rapid.T) string {
			return rapidMessyAbs(t, f.root, "absent", "..", "inside.txt")
		}},
		{name: "root-itself", path: func(t *rapid.T) string {
			if rapid.Bool().Draw(t, "dot") {
				return rapidMessyAbs(t, f.root, ".")
			}
			return f.root
		}},
		{name: "credential-ssh-direct", path: func(t *rapid.T) string {
			return rapidMessyAbs(t, f.home, ".ssh", "id_rsa")
		}},
		{name: "credential-aws-direct", path: func(t *rapid.T) string {
			return rapidMessyAbs(t, f.home, ".aws", "credentials")
		}},
		{name: "credential-symlink-ssh", path: func(t *rapid.T) string {
			return rapidMessyAbs(t, f.root, "cred", "id_rsa")
		}},
		{name: "credential-symlink-aws", path: func(t *rapid.T) string {
			return rapidMessyAbs(t, f.root, "cred-aws", "credentials")
		}},
		{name: "credential-hardlink", path: func(t *rapid.T) string {
			return rapidMessyAbs(t, f.root, "cred-hardlink")
		}},
		{name: "relative-outside-cwd", cwd: func(t *rapid.T) string {
			return f.outside
		}, path: func(t *rapid.T) string {
			return rapidMessyJoin(t, "notes.md")
		}},
		{name: "relative-invalid-cwd", cwd: func(t *rapid.T) string {
			return "relative/cwd"
		}, path: func(t *rapid.T) string {
			return rapidMessyJoin(t, "..", "root", "existing.txt")
		}},
		{name: "relative-empty-cwd", cwd: func(t *rapid.T) string {
			return ""
		}, path: func(t *rapid.T) string {
			return rapidMessyJoin(t, "..", "root", "existing.txt")
		}},
	}
}

// TestRapidWritablePathContainmentAgainstRealFilesystem drives CheckPaths with real nested
// symlinks, dangling links, loops, dot segments, duplicate slashes, sibling-prefix traps and
// credential paths, comparing every decision with an independent containment oracle.
func TestRapidWritablePathContainmentAgainstRealFilesystem(t *testing.T) {
	f := rapidNewPathFixture(t)
	// Only f.root is writable: root2 is the sibling prefix trap and has no permission.
	roots := []string{f.root}
	canonicalRoots := rapidOracleCanonicalRoots(f.home, roots)
	if !slices.Equal(canonicalRoots, []string{f.root}) {
		t.Fatalf("fixture canonical roots = %v, want [%s]", canonicalRoots, f.root)
	}
	cases := rapidPathCases(f)
	enforce := New(ModeEnforce, f.home, roots)
	confirm := New(ModeConfirm, f.home, roots)
	if !slices.Equal(enforce.roots, canonicalRoots) || !slices.Equal(confirm.roots, canonicalRoots) {
		t.Fatalf("New roots = %v / %v, want %v", enforce.roots, confirm.roots, canonicalRoots)
	}
	hits := map[string]int{}
	required := []string{
		"mode:" + ModeEnforce,
		"mode:" + ModeConfirm,
		"syntax:style-/",
		"syntax:style-//",
		"syntax:style-/./",
		"syntax:style-/.//",
		"syntax:double-slash",
		"syntax:dot-segment",
	}
	for _, tc := range cases {
		required = append(required, "case:"+tc.name)
	}
	rapid.Check(t, func(t *rapid.T) {
		for _, tc := range cases {
			cwd := f.root
			if tc.cwd != nil {
				cwd = tc.cwd(t)
			}
			path := tc.path(t)
			hits["case:"+tc.name]++
			if strings.Contains(path, "//") {
				hits["syntax:double-slash"]++
			}
			if strings.Contains(path, "/./") || strings.Contains(path, "/.") && strings.HasSuffix(path, "/.") {
				hits["syntax:dot-segment"]++
			}
			oracleAllow := rapidOracleCheckPaths(f.home, canonicalRoots, cwd, []string{path})
			if oracleAllow != tc.allow {
				t.Fatalf("fixture/oracle mismatch for %s path=%q cwd=%q: oracle=%v want=%v", tc.name, path, cwd, oracleAllow, tc.allow)
			}
			if filepath.IsAbs(path) {
				if eval, err := filepath.EvalSymlinks(path); err == nil {
					resolved, ok := resolveWritePath(path)
					if !ok || resolved != filepath.Clean(eval) {
						t.Fatalf("resolveWritePath(%q) = (%q, %v), EvalSymlinks gave %q", path, resolved, ok, eval)
					}
				}
			}
			for _, mode := range []string{ModeEnforce, ModeConfirm} {
				hits["mode:"+mode]++
				b := enforce
				if mode == ModeConfirm {
					b = confirm
				}
				decision := b.CheckPaths(cwd, []string{path})
				if tc.allow {
					if decision.Action() != Allow {
						t.Fatalf("mode=%s case=%s path=%q cwd=%q: got %+v, want Allow", mode, tc.name, path, cwd, decision)
					}
					if decision.Kind() != "" || decision.Target() != "" || decision.Reason() != "" {
						t.Fatalf("Allow decision carries refusal fields: %+v", decision)
					}
					continue
				}
				wantAction := Deny
				if mode == ModeConfirm {
					wantAction = Confirm
				}
				if decision.Action() != wantAction {
					t.Fatalf("mode=%s case=%s path=%q cwd=%q: got %+v, want action %d", mode, tc.name, path, cwd, decision, wantAction)
				}
				if decision.Kind() == "" || decision.Target() == "" {
					t.Fatalf("refusal missing kind/target: %+v", decision)
				}
				if !strings.Contains(decision.Reason(), "Use agent_send") || !strings.Contains(decision.Reason(), "task_plan") {
					t.Fatalf("refusal missing delegate guidance: %q", decision.Reason())
				}
				if !strings.Contains(decision.Reason(), "Writable directories: "+f.root) {
					t.Fatalf("outside-root refusal missing writable roots: %q", decision.Reason())
				}
				if !utf8.ValidString(decision.Reason()) {
					t.Fatalf("refusal reason is not valid UTF-8: %q", decision.Reason())
				}
				denied := decision.AsDenied()
				if denied.Action() != Deny || denied.Kind() != decision.Kind() || denied.Target() != decision.Target() || denied.Reason() != decision.Reason() {
					t.Fatalf("AsDenied changed fields: %+v -> %+v", decision, denied)
				}
				reworded := decision.WithReason("custom reason")
				if reworded.Action() != decision.Action() || reworded.Kind() != decision.Kind() || reworded.Target() != decision.Target() || reworded.Reason() != "custom reason" {
					t.Fatalf("WithReason changed fields: %+v -> %+v", decision, reworded)
				}
			}
		}
		for _, sep := range []string{"/", "//", "/./", "/.//"} {
			style := "syntax:style-" + sep
			hits[style]++
			if strings.Contains(sep, "//") {
				hits["syntax:double-slash"]++
			}
			if strings.Contains(sep, ".") {
				hits["syntax:dot-segment"]++
			}
			path := f.root + sep + "existing.txt"
			decision := enforce.CheckPaths(f.root, []string{path})
			if decision.Action() != Allow {
				t.Fatalf("separator style %q path %q denied: %+v", sep, path, decision)
			}
		}
	})
	rapidRequireBranchHits(t, hits, required)
}

// TestRapidResolveWritePathDifferential fuzzes raw path spellings against the independent
// reference resolver and, whenever the operating system can resolve the path, against EvalSymlinks.
func TestRapidResolveWritePathDifferential(t *testing.T) {
	f := rapidNewPathFixture(t)
	starts := []string{
		f.root,
		filepath.Join(f.root, "a"),
		filepath.Join(f.root, "deep"),
		f.outside,
		f.home,
		filepath.Join(f.base, "existing"),
	}
	tokens := []string{
		"existing.txt", "notes.md", "a", "b", "..", ".", "",
		"escape", "escape-rel", "escape-trap", "dangling-in", "dangling-out",
		"loop", "la", "lb", "alias", "link-in-file", "link-out-file",
		"cred", "cred-aws", "cred-hardlink", ".ssh", "id_rsa", "later",
		"file.txt", "existing",
	}
	featured := []struct {
		name  string
		parts []string
	}{
		{"plain", []string{"existing.txt"}},
		{"inside-dotdot", []string{"a", "b", "..", "..", "existing.txt"}},
		{"outside-dotdot", []string{"..", "outside", "notes.md"}},
		{"escape-abs", []string{"a", "escape", "notes.md"}},
		{"escape-rel", []string{"deep", "escape-rel", "notes.md"}},
		{"escape-trap-dotdot", []string{"a", "escape-trap", "..", "existing", "notes.md"}},
		{"dangling-in", []string{"dangling-in"}},
		{"dangling-out", []string{"dangling-out"}},
		{"loop", []string{"loop"}},
		{"loop-mutual", []string{"la"}},
		{"loop-dotdot", []string{"loop", "..", "existing.txt"}},
		{"missing-dotdot", []string{"absent", "..", "inside.txt"}},
		{"credential", []string{"cred", "id_rsa"}},
		{"hardlink", []string{"cred-hardlink"}},
		{"dot", []string{".", "a", ".", "existing.txt"}},
		{"empty-segments", []string{"", "a", "", "existing.txt"}},
	}
	hits := map[string]int{}
	required := []string{}
	for _, start := range starts {
		required = append(required, "start:"+filepath.Base(start))
	}
	for _, feature := range featured {
		required = append(required, "feature:"+feature.name)
	}
	for _, sep := range rapidMessySeparators {
		required = append(required, "sep:"+sep)
	}
	rapid.Check(t, func(t *rapid.T) {
		for _, start := range starts {
			path := start + "/existing.txt"
			got, ok := resolveWritePath(path)
			want, wantOK := rapidOracleResolve(path)
			hits["start:"+filepath.Base(start)]++
			if got != want || ok != wantOK {
				t.Fatalf("resolveWritePath(%q) = (%q, %v), oracle = (%q, %v)", path, got, ok, want, wantOK)
			}
		}
		for _, feature := range featured {
			path := rapidMessyAbs(t, f.root, feature.parts...)
			hits["feature:"+feature.name]++
			got, ok := resolveWritePath(path)
			want, wantOK := rapidOracleResolve(path)
			if got != want || ok != wantOK {
				t.Fatalf("%s: resolveWritePath(%q) = (%q, %v), oracle = (%q, %v)", feature.name, path, got, ok, want, wantOK)
			}
			if eval, err := filepath.EvalSymlinks(path); err == nil {
				if !ok || got != filepath.Clean(eval) {
					t.Fatalf("%s: resolveWritePath(%q) = (%q, %v), EvalSymlinks gave %q", feature.name, path, got, ok, eval)
				}
			}
		}
		for _, sep := range rapidMessySeparators {
			path := f.root + sep + "a" + sep + "existing.txt"
			hits["sep:"+sep]++
			got, ok := resolveWritePath(path)
			want, wantOK := rapidOracleResolve(path)
			if got != want || ok != wantOK {
				t.Fatalf("sep %q: resolveWritePath(%q) = (%q, %v), oracle = (%q, %v)", sep, path, got, ok, want, wantOK)
			}
		}
		start := rapid.SampledFrom(starts).Draw(t, "random_start")
		count := rapid.IntRange(1, 6).Draw(t, "token_count")
		parts := make([]string, 0, count)
		for i := 0; i < count; i++ {
			parts = append(parts, rapid.SampledFrom(tokens).Draw(t, "token"))
		}
		path := rapidMessyAbs(t, start, parts...)
		got, ok := resolveWritePath(path)
		want, wantOK := rapidOracleResolve(path)
		if got != want || ok != wantOK {
			t.Fatalf("random resolveWritePath(%q) = (%q, %v), oracle = (%q, %v)", path, got, ok, want, wantOK)
		}
		if ok && (!filepath.IsAbs(got) || filepath.Clean(got) != got) {
			t.Fatalf("resolveWritePath(%q) returned non-canonical absolute path %q", path, got)
		}
	})
	rapidRequireBranchHits(t, hits, required)
}

// TestRapidResolveCommandGatePathKeepsSymlinkSafety checks command_gate's tolerant resolver
// against the same fixture: loops fail closed, real paths resolve through EvalSymlinks, and
// dangling links resolve to their link target.
func TestRapidResolveCommandGatePathKeepsSymlinkSafety(t *testing.T) {
	f := rapidNewPathFixture(t)
	fallback := func(string) string { return "/fallback" }
	hits := map[string]int{}
	required := []string{"existing", "dangling", "missing", "escape"}
	// Symlink loops fail closed: resolving them deliberately costs many hops, so check the fixed
	// loop spellings once and keep the randomized spellings on the faster resolution paths.
	for _, loop := range []string{"loop", "la", "lb"} {
		path := filepath.Join(f.root, loop)
		if got, ok := ResolveCommandGatePath(path, fallback); ok {
			t.Fatalf("ResolveCommandGatePath(%q) accepted symlink loop: %q", path, got)
		}
	}
	rapid.Check(t, func(t *rapid.T) {
		existing := rapidMessyAbs(t, f.root, "a", "b", "notes.md")
		hits["existing"]++
		if got, ok := ResolveCommandGatePath(existing, fallback); !ok || got != filepath.Join(f.root, "a", "b", "notes.md") {
			t.Fatalf("ResolveCommandGatePath(%q) = (%q, %v)", existing, got, ok)
		}
		dangling := rapidMessyAbs(t, f.root, "dangling-in")
		hits["dangling"]++
		if got, ok := ResolveCommandGatePath(dangling, fallback); !ok || got != filepath.Join(f.root, "later", "file.txt") {
			t.Fatalf("ResolveCommandGatePath(%q) = (%q, %v), want dangling target", dangling, got, ok)
		}
		missing := rapidMessyAbs(t, f.root, "pending", "file.txt")
		hits["missing"]++
		if got, ok := ResolveCommandGatePath(missing, fallback); !ok || got != filepath.Join(f.root, "pending", "file.txt") {
			t.Fatalf("ResolveCommandGatePath(%q) = (%q, %v)", missing, got, ok)
		}
		escape := rapidMessyAbs(t, f.root, "a", "escape", "notes.md")
		hits["escape"]++
		if got, ok := ResolveCommandGatePath(escape, fallback); !ok || got != filepath.Join(f.outside, "notes.md") {
			t.Fatalf("ResolveCommandGatePath(%q) = (%q, %v), want outside target", escape, got, ok)
		}
	})
	rapidRequireBranchHits(t, hits, required)
}
