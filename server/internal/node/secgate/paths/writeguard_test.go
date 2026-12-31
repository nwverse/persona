package paths

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/proto"
)

// Only folders in the home are writable; Persona's own folders, the Library, secret folders and everything outside
// stay read-only, however the path gets there (../, a link).
func TestWritableDir(t *testing.T) {
	home := t.TempDir()
	n := testGuard(home)
	outside := t.TempDir()
	for _, d := range []string{".persona/data", ".persona", "Library/Preferences", ".ssh", "proj/sub"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(home, "proj", "out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "proj", "sub"), filepath.Join(home, "inlink")); err != nil {
		t.Fatal(err)
	}
	ok := []struct{ path, cwd string }{
		{"~", ""}, {"~/proj", ""}, {home + "/proj/sub", ""}, {"sub", home + "/proj"}, {"~/inlink", ""},
		{"~/proj/sub/..", ""},
	}
	for _, c := range ok {
		if _, _, err := n.WritableDir(c.path, c.cwd); err != nil {
			t.Errorf("%q (cwd %q): %v", c.path, c.cwd, err)
		}
	}
	refused := []struct{ path, cwd, why string }{
		{outside, "", "outside the home"},
		{"~/proj/out", "", "a link out of the home"},
		{"~/proj/../..", "", "../ above the home"},
		{"../../..", home + "/proj", "relative ../ above the home"},
		{"~/.persona", "", "Persona's folder"},
		{"~/.persona/data", "", "inside Persona's folder"},
		{"~/.PERSONA", "", "Persona's folder in another case"},
		{"~/.persona", "", "the old Persona folder"},
		{"~/Library/Preferences", "", "the Library"},
		{"~/.ssh", "", "a secret folder"},
		{"/", "", "the root"},
		{"", home, "no path"},
	}
	for _, c := range refused {
		if _, _, err := n.WritableDir(c.path, c.cwd); err == nil {
			t.Errorf("%s (%q) was writable", c.why, c.path)
		}
	}
	if _, _, err := n.WritableDir(outside, ""); runtimeextras.RPCCode(err) != proto.CodeReadOnly {
		t.Errorf("outside the home: code %q, want %q", runtimeextras.RPCCode(err), proto.CodeReadOnly)
	}
	if err := os.WriteFile(filepath.Join(home, "proj", "a.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := n.WritableDir("~/proj/a.txt", ""); err == nil {
		t.Error("a file was taken as a folder")
	}
	if _, _, err := testGuard("").WritableDir("/tmp", ""); err == nil {
		t.Error("a node with no home wrote somewhere")
	}
}

func TestWritableDirCustomDataDir(t *testing.T) {
	home := t.TempDir()
	n := testGuard(home)
	if err := os.Mkdir(filepath.Join(home, "proj"), 0o755); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(home, "persona-state")
	t.Setenv("PERSONA_HOME", state)
	for _, d := range []string{"persona-state/extensions/demo", "persona-state/data"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(state, filepath.Join(home, "proj", "state")); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"~/persona-state", "~/persona-state/extensions/demo", "~/persona-state/data", "~/proj/state/extensions"} {
		if _, _, err := n.WritableDir(dir, ""); runtimeextras.RPCCode(err) != proto.CodeReadOnly {
			t.Errorf("%s: %v, want %s", dir, err, proto.CodeReadOnly)
		}
	}
	if _, _, err := n.WritableDir("~/proj", ""); err != nil {
		t.Errorf("a project folder beside the data folder: %v", err)
	}

	n = testGuard(t.TempDir())
	if err := os.Mkdir(filepath.Join(n.home, "proj"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_HOME", "~")
	for _, dir := range []string{"~", "~/proj"} {
		if _, _, err := n.WritableDir(dir, ""); err != nil {
			t.Errorf("PERSONA_HOME=~: %s: %v", dir, err)
		}
	}
}

func TestScratchWritableWithinProtectedState(t *testing.T) {
	// .persona/scratch writable while keeping .persona state & credentials strictly protected.
	home := t.TempDir()
	n := testGuard(home)
	scratchDir := filepath.Join(home, ".persona", "scratch")
	for _, d := range []string{
		scratchDir,
		filepath.Join(home, ".persona", "data"),
		filepath.Join(home, ".ssh"),
		filepath.Join(home, ".aws"),
		filepath.Join(home, "Library", "Preferences"),
	} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := n.WritableDir("~/.persona/scratch", ""); err != nil {
		t.Errorf("~/.persona/scratch refused: %v, want writable", err)
	}
	scratchFile := filepath.Join(scratchDir, "helper.sh")
	if err := n.Writable(scratchFile); err != nil {
		t.Errorf("writable(%q) = %v, want nil", scratchFile, err)
	}
	if err := n.WritableTree(filepath.Join(scratchDir, "sub")); err != nil {
		t.Errorf("writableTree(scratch/sub) = %v, want nil", err)
	}
	// Redlines: .persona root, data, hub.json, manager.json/private key inside scratch, .ssh, .aws,
	// Library, and relocating/trashing the scratch root itself must remain refused.
	for _, denied := range []string{
		filepath.Join(home, ".persona"),
		filepath.Join(home, ".persona", "hub.json"),
		filepath.Join(home, ".persona", "data", "state.db"),
		filepath.Join(scratchDir, "manager.json"),
		filepath.Join(scratchDir, "id_ed25519"),
		filepath.Join(scratchDir, ".persona", "hub.json"),
		filepath.Join(home, ".ssh", "id_ed25519"),
		filepath.Join(home, ".aws", "credentials"),
		filepath.Join(home, "Library", "Preferences", "p.plist"),
	} {
		if err := n.Writable(denied); err == nil {
			t.Errorf("redline: writable(%q) succeeded, want refused", denied)
		}
	}
	if err := n.WritableTree(scratchDir); err == nil {
		t.Errorf("redline: writableTree(%q) succeeded, want refused", scratchDir)
	}
	if runtime.GOOS != "windows" {
		if err := os.Symlink(filepath.Join(home, ".persona", "hub.json"), filepath.Join(scratchDir, "hub-link.json")); err != nil {
			t.Fatal(err)
		}
		if _, err := n.RealPath(filepath.Join(scratchDir, "hub-link.json")); err == nil {
			t.Errorf("redline: symlink from scratch to hub.json was not refused")
		}
	}

	// Custom PERSONA_HOME scratch is writable while custom PERSONA_HOME state stays protected.
	homeCustom := t.TempDir()
	nCustom := testGuard(homeCustom)
	customState := filepath.Join(homeCustom, "persona-state")
	t.Setenv("PERSONA_HOME", customState)
	if err := os.MkdirAll(filepath.Join(customState, "scratch"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := nCustom.WritableDir("~/persona-state/scratch", ""); err != nil {
		t.Errorf("custom PERSONA_HOME scratch refused: %v, want writable", err)
	}
	if err := nCustom.Writable(filepath.Join(customState, "hub.json")); err == nil {
		t.Errorf("redline: custom PERSONA_HOME hub.json was writable")
	}
}
