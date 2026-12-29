package readonlycmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestGoListPathGuardDeniesRootHomeAndExternalProtectedTrees(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cwd := filepath.Join(home, "repo")
	sub := filepath.Join(cwd, "sub")
	outsideSecret := filepath.Join(t.TempDir(), "outside-secret")
	outsideSymlink := filepath.Join(t.TempDir(), "outside-symlink")
	outsideClean := filepath.Join(t.TempDir(), "outside-clean")

	for _, dir := range []string{
		sub,
		filepath.Join(home, ".ssh"),
		filepath.Join(home, ".persona"),
		filepath.Join(outsideSecret, "nested"),
		filepath.Join(outsideSymlink, "nested"),
		filepath.Join(outsideClean, "pkg"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outsideSecret, "nested", ".env"), []byte("TOKEN=secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".ssh", "id_ed25519"), []byte("KEY\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, ".ssh"), filepath.Join(outsideSymlink, "nested", "keys")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outsideClean, "pkg", "doc.go"), []byte("package pkg\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rawCmd := func(cmd string) json.RawMessage {
		raw, err := json.Marshal(map[string]string{"command": cmd})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}

	// Root wildcard patterns and crafted ellipsis + parent-traversal patterns must be denied across all scopes.
	rootAndBareDenied := []string{
		"go list /...",
		"go list -e /...",
		"go list -json /...",
		"go list /.../pkg",
		"go list /tmp...",
		"go list ///...",
		"go list ...",
		"go list .../pkg",
		// Crafted `..` segments around or after `...` that Go's path.Clean redirects.
		"go list ./.../..",
		"go list ./.../../..",
		"go list ./.../../../outside/...",
		"go list ./sub/.../../../..",
		"go list ./sub/.../../../outside/...",
		"go list ./sub/a.../../../..",
		"go list ../...",
		"go list ../outside/...",
		"go list pkg/../../outside/...",
		"go list " + cwd + "/.../../..",
		"go list " + outsideClean + "/nested/../...",
	}
	for _, cmd := range rootAndBareDenied {
		raw := rawCmd(cmd)
		if Safe(raw, cwd) {
			t.Errorf("Safe(%q) = true, want false", cmd)
		}
		if SafeCard(raw, cwd, false) {
			t.Errorf("SafeCard(%q) = true, want false", cmd)
		}
		if SafeForDispatch(raw, cwd) {
			t.Errorf("SafeForDispatch(%q) = true, want false", cmd)
		}
		if WorkspaceReadAt(raw, cwd, cwd, nil) {
			t.Errorf("WorkspaceReadAt(%q) = true, want false", cmd)
		}
	}

	// Filesystem root, home directory, and external trees containing protected files or symlinks
	// must be denied by node-local dispatch.
	dispatchDenied := []string{
		"go list /",
		"go list " + home,
		"go list " + home + "/...",
		"go list " + home + "/.../pkg",
		"go list " + home + "/repo...",
		"go list " + outsideSecret + "/...",
		"go list " + outsideSecret + "/.../nested",
		"go list " + outsideSecret + "/nest...",
		"go list " + outsideSymlink + "/...",
		"go list " + outsideSymlink + "/.../nested",
		"go list " + outsideSecret + "/nested/../...",
		"go list foo/../..",
		"go list " + cwd + "/..",
	}
	for _, cmd := range dispatchDenied {
		raw := rawCmd(cmd)
		if SafeForDispatch(raw, cwd) {
			t.Errorf("SafeForDispatch(%q) = true, want false", cmd)
		}
		if WorkspaceReadAt(raw, cwd, cwd, nil) {
			t.Errorf("WorkspaceReadAt(%q) = true, want false", cmd)
		}
	}

	// Strict workspace confinement must deny even a clean external tree.
	if WorkspaceReadAt(rawCmd("go list "+outsideClean+"/..."), cwd, cwd, nil) {
		t.Errorf("WorkspaceReadAt(outsideClean/...) = true, want false")
	}

	// Legitimate workspace and clean external patterns must remain allowed.
	allowed := []string{
		"go list",
		"go list .",
		"go list ./...",
		"go list ./sub",
		"go list ./sub/...",
		"go list ./sub/.../leaf",
		"go list -json ./...",
		"go list -mod=readonly ./...",
		"go list std",
		"go list " + outsideClean + "/...",
		"go list " + outsideClean + "/pkg",
	}
	for _, cmd := range allowed {
		raw := rawCmd(cmd)
		if !SafeForDispatch(raw, cwd) {
			t.Errorf("SafeForDispatch(%q) = false, want true", cmd)
		}
	}
	for _, cmd := range []string{"go list ./...", "go list ./sub", "go list ./sub/...", "go list ./sub/.../leaf"} {
		raw := rawCmd(cmd)
		if !Safe(raw, cwd) {
			t.Errorf("Safe(%q) = false, want true", cmd)
		}
		if !WorkspaceReadAt(raw, cwd, cwd, nil) {
			t.Errorf("WorkspaceReadAt(%q) = false, want true", cmd)
		}
	}
}

func TestRapidGoListPathGuardInvariants(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cwd := filepath.Join(home, "repo")
	outsideSecret := filepath.Join(t.TempDir(), "ext-secret")
	for _, dir := range []string{
		filepath.Join(cwd, "a", "b"),
		filepath.Join(home, ".persona"),
		filepath.Join(outsideSecret, "deep"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outsideSecret, "deep", ".env"), []byte("K=V\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	rawCmd := func(pattern string) json.RawMessage {
		raw, _ := json.Marshal(map[string]string{"command": "go list " + pattern})
		return raw
	}

	rapid.Check(t, func(rt *rapid.T) {
		seg := rapid.StringMatching(`[a-z]{1,6}`).Draw(rt, "seg")
		kind := rapid.IntRange(0, 8).Draw(rt, "kind")
		switch kind {
		case 0:
			// Root-anchored patterns (with or without ellipsis) must always fail closed.
			pat := rapid.SampledFrom([]string{
				"/",
				"/...",
				"/.../" + seg,
				"/" + seg + "...",
				strings.Repeat("/", rapid.IntRange(2, 4).Draw(rt, "slashes")) + "...",
			}).Draw(rt, "root_pat")
			raw := rawCmd(pat)
			if Safe(raw, cwd) || SafeForDispatch(raw, cwd) || WorkspaceReadAt(raw, cwd, cwd, nil) {
				rt.Fatalf("root pattern %q was allowed", pat)
			}
		case 1:
			// Home-anchored patterns must always be denied on local dispatch and workspace scopes.
			pat := rapid.SampledFrom([]string{
				home,
				home + "/...",
				home + "/.../" + seg,
				home + "/" + seg + "...",
			}).Draw(rt, "home_pat")
			raw := rawCmd(pat)
			if SafeForDispatch(raw, cwd) || WorkspaceReadAt(raw, cwd, cwd, nil) {
				rt.Fatalf("home pattern %q was allowed", pat)
			}
		case 2:
			// Bare ellipsis patterns without a safe prefix must be denied.
			pat := rapid.SampledFrom([]string{
				"...",
				".../" + seg,
				"." + seg + "...",
			}).Draw(rt, "bare_pat")
			raw := rawCmd(pat)
			if Safe(raw, cwd) || SafeForDispatch(raw, cwd) || WorkspaceReadAt(raw, cwd, cwd, nil) {
				rt.Fatalf("bare ellipsis pattern %q was allowed", pat)
			}
		case 3:
			// External directory containing a protected file must deny any ellipsis traversal.
			pat := rapid.SampledFrom([]string{
				outsideSecret + "/...",
				outsideSecret + "/.../" + seg,
				outsideSecret + "/" + seg + "...",
			}).Draw(rt, "ext_pat")
			raw := rawCmd(pat)
			if SafeForDispatch(raw, cwd) || WorkspaceReadAt(raw, cwd, cwd, nil) {
				rt.Fatalf("external protected tree pattern %q was allowed", pat)
			}
		case 4:
			// Crafted ellipsis patterns containing `..` segments before or after `...` must fail closed.
			ups := strings.Repeat("/..", rapid.IntRange(1, 3).Draw(rt, "ups"))
			pat := rapid.SampledFrom([]string{
				"./..." + ups,
				"./..." + ups + "/" + seg + "/...",
				"./a/..." + ups,
				"./a/..." + ups + "/" + seg + "/...",
				"./a/" + seg + "..." + ups,
				"../" + seg + "/...",
				seg + ups + "/" + seg + "/...",
				cwd + "/..." + ups,
			}).Draw(rt, "dotdot_ellipsis_pat")
			raw := rawCmd(pat)
			if Safe(raw, cwd) || SafeCard(raw, cwd, false) || SafeForDispatch(raw, cwd) || WorkspaceReadAt(raw, cwd, cwd, nil) {
				rt.Fatalf("parent-traversal ellipsis pattern %q was allowed", pat)
			}
		case 5:
			// Non-dot patterns whose cleaned form escapes to `..` (home directory) must fail closed.
			pat := rapid.SampledFrom([]string{
				seg + "/../..",
				seg + "/" + seg + "/../../..",
				"./a/../../..",
				cwd + "/..",
			}).Draw(rt, "clean_escape_pat")
			raw := rawCmd(pat)
			if Safe(raw, cwd) || SafeForDispatch(raw, cwd) || WorkspaceReadAt(raw, cwd, cwd, nil) {
				rt.Fatalf("cleaned parent-escape pattern %q was allowed", pat)
			}
		case 6, 7, 8:
			// Clean workspace-relative patterns must remain allowed.
			pat := rapid.SampledFrom([]string{
				".",
				"./...",
				"./a",
				"./a/...",
				"./a/.../" + seg,
				"./a/b",
			}).Draw(rt, "ws_pat")
			raw := rawCmd(pat)
			if !Safe(raw, cwd) || !SafeForDispatch(raw, cwd) || !WorkspaceReadAt(raw, cwd, cwd, nil) {
				rt.Fatalf("workspace pattern %q was unexpectedly denied", pat)
			}
		}
	})
}
