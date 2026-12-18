package readonlycmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// dotdotFixture reproduces the O55 logical/physical cwd confusion: a deep
// in-root symlink lnk -> a/b/c plus a same-name protected decoy deep.txt.
type dotdotFixture struct {
	base, root, outside, state string
}

func setupDotDotFixture(t *testing.T) dotdotFixture {
	t.Helper()
	base := t.TempDir()
	f := dotdotFixture{
		base:    base,
		root:    filepath.Join(base, "root"),
		outside: filepath.Join(base, "outside"),
		state:   filepath.Join(base, "state"),
	}
	mustMkdir := func(p string) {
		t.Helper()
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{
		f.root,
		filepath.Join(f.root, "a", "b", "c"),
		filepath.Join(f.root, "sub"),
		filepath.Join(f.root, "links"),
		filepath.Join(f.root, ".ssh"),
		filepath.Join(f.outside, "deeper"),
		f.state,
	} {
		mustMkdir(d)
	}
	mustWrite := func(p, s string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(filepath.Join(f.root, "README.md"), "# root\n")
	mustWrite(filepath.Join(f.root, "sub", "deep.txt"), "sub deep\n")
	mustWrite(filepath.Join(f.root, "a", "b", "c", "a.go"), "package c\n")
	mustWrite(filepath.Join(f.root, ".ssh", "id_rsa"), "FAKE KEY NOT REAL\n")
	mustWrite(filepath.Join(f.outside, "plain.txt"), "outside plain\n")
	mustWrite(filepath.Join(f.state, "state.txt"), "state\n")
	mustLink := func(target, link string) {
		t.Helper()
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	// Protected same-name decoy: a logical cwd that lands back at root lets a
	// later cat follow this link to the fabricated credential.
	mustLink(filepath.Join(".ssh", "id_rsa"), filepath.Join(f.root, "deep.txt"))
	// Deep in-root symlink: bash -L "lnk/.." returns to root lexically, while a
	// physical-first resolution lands in root/a/b.
	mustLink(filepath.Join("a", "b", "c"), filepath.Join(f.root, "lnk"))
	mustLink(filepath.Join("..", "sub"), filepath.Join(f.root, "links", "inside-dir"))
	// External ordinary directory link.
	mustLink(filepath.Join(f.outside, "deeper"), filepath.Join(f.root, "extlnk"))
	// A symlinked start cwd (same class as /home/user -> /data00/home/user).
	mustLink(f.root, filepath.Join(base, "alias-root"))
	// Non-searchable directory for the deterministic ';' cd-failure case.
	noperm := filepath.Join(f.root, "noperm")
	mustMkdir(noperm)
	if err := os.Chmod(noperm, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(noperm, 0o755) })
	return f
}

func evalDotDot(t *testing.T, f dotdotFixture, cwd, cmd string) Verdict {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"command": cmd})
	if err != nil {
		t.Fatal(err)
	}
	return EvaluateForDispatch(raw, cwd, nil, f.state)
}

// TestCDChainLogicalPhysicalDotDotGuard pins the O55 B01-B07 bypass family:
// a symlink crossed by ".." under default/-L must fail closed instead of
// propagating the physical-first cwd and letting a missing relative path be
// tolerated while the real shell reads a protected decoy.
func TestCDChainLogicalPhysicalDotDotGuard(t *testing.T) {
	f := setupDotDotFixture(t)
	denyCases := []struct {
		id   string
		cmd  string
		code string // "" = any deny code
	}{
		{"B01-link-dotdot", "cd lnk/.. && cat deep.txt", "deny_cd_chain"},
		{"B02-link-then-dotdot", "cd lnk && cd .. && cat deep.txt", "deny_cd_chain"},
		{"B03-L-link-dotdot", "cd -L lnk/.. && cat deep.txt", "deny_cd_chain"},
		{"B04-ext-link-then-dotdot", "cd extlnk && cd .. && cat deep.txt", "deny_cd_chain"},
		{"B05-semicolon-variant", "cd lnk; cd ..; sed -n 1p deep.txt", "deny_cd_chain"},
		{"B07-inside-dir-dotdot", "cd links/inside-dir/.. && cat deep.txt", "deny_cd_chain"},
		// A nonexistent component before ".." is rejected by the path gate.
		{"missing-component-dotdot", "cd nope/.. && cat deep.txt", ""},
		{"negated", "! cd sub && cat deep.txt", "deny_cd_chain"},
	}
	for _, tc := range denyCases {
		t.Run(tc.id, func(t *testing.T) {
			v := evalDotDot(t, f, f.root, tc.cmd)
			if v.Allowed {
				t.Fatalf("%s %q = ALLOW, want deny (code=%s subject=%s)", tc.id, tc.cmd, v.Code, v.Subject)
			}
			if tc.code != "" && v.Code != tc.code {
				t.Fatalf("%s %q code=%s, want %s", tc.id, tc.cmd, v.Code, tc.code)
			}
		})
	}

	allowCases := []struct {
		id  string
		cmd string
	}{
		// -P resolves ".." physically and stays on the safe a/b directory.
		{"B06-P-consistent", "cd -P lnk/.. && cat deep.txt"},
		// ".." through a real directory is lexically and physically identical.
		{"real-dir-dotdot", "cd sub/.. && cat README.md"},
		{"real-dir-separate-dotdot", "cd sub && cd .. && cat README.md"},
		// Entering a symlink without a following ".." is unambiguous.
		{"plain-symlink-entry", "cd lnk && cat a.go"},
		{"inside-dir-entry", "cd links/inside-dir && cat deep.txt"},
	}
	for _, tc := range allowCases {
		t.Run(tc.id, func(t *testing.T) {
			v := evalDotDot(t, f, f.root, tc.cmd)
			if !v.Allowed {
				t.Fatalf("%s %q = deny code=%s subject=%s, want allow", tc.id, tc.cmd, v.Code, v.Subject)
			}
		})
	}
}

// TestCDChainStartCwdSymlinkDotDot covers the case where the dispatch cwd
// itself is reached through a deep symlink. The raw logical cwd must be used for
// lexical ".." so the checker does not assume the physical parent.
func TestCDChainStartCwdSymlinkDotDot(t *testing.T) {
	f := setupDotDotFixture(t)
	// cwd is the deep symlink root/lnk -> root/a/b/c.
	v := evalDotDot(t, f, filepath.Join(f.root, "lnk"), "cd .. && cat deep.txt")
	if v.Allowed {
		t.Fatalf("symlinked start cwd + '..' = ALLOW, want deny (code=%s)", v.Code)
	}
	if v.Code != "deny_cd_chain" {
		t.Fatalf("code=%s, want deny_cd_chain", v.Code)
	}

	// A direct alias root (same parent) keeps lexical and physical parents equal,
	// so a normal relative cd remains provable.
	v = evalDotDot(t, f, filepath.Join(f.base, "alias-root"), "cd sub && cat deep.txt")
	if !v.Allowed {
		t.Fatalf("alias-root start with plain cd = deny code=%s, want allow", v.Code)
	}
}

// TestCDChainInaccessibleSemicolon covers the deterministic ';' cd-failure
// counterexample: a non-searchable target must be rejected at the cd segment so
// the following segment is not checked against a cwd the shell would not use.
func TestCDChainInaccessibleSemicolon(t *testing.T) {
	f := setupDotDotFixture(t)
	v := evalDotDot(t, f, f.root, "cd noperm; cat deep.txt")
	if v.Allowed {
		t.Fatalf("inaccessible cd with ';' = ALLOW, want deny")
	}
	if runtime.GOOS == "linux" && v.Code != "deny_cd_chain" {
		t.Fatalf("linux X_OK guard code=%s, want deny_cd_chain", v.Code)
	}
}

func TestDirSearchableReflectsMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits are not the Windows access model")
	}
	if os.Geteuid() == 0 {
		t.Skip("root bypasses execute permission bits")
	}
	dir := t.TempDir()
	if !dirSearchable(dir) {
		t.Fatal("fresh 0755 temp dir should be searchable")
	}
	if err := os.Chmod(dir, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if dirSearchable(dir) {
		t.Fatal("0600 directory must not be searchable by the owner without x bit")
	}
}
