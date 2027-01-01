package cursor

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCursorHooksRespectTheOptOut(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".persona")
	if err := os.MkdirAll(filepath.Join(home, ".cursor"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_CURSOR_HOME", "")
	local := &Local{}
	settings := NewHooksSettings(home, dir, "/opt/personad", false, nil, nil)
	logf := func(string, ...any) {}
	hooksFile := HooksFile(home)
	// Disabled (no history, no Cursor launcher): EnsureHooks does not touch ~/.cursor/hooks.json.
	local.ensureHooks(settings, logf)
	if _, err := os.Stat(hooksFile); !os.IsNotExist(err) {
		t.Fatal("wrote the hooks while Cursor was disabled")
	}

	// Enabled, but opted out: neither EnsureHooks nor EnsureHooksForLaunch writes hooks.json.
	local.SetHistoryEnabled(true)
	if err := os.WriteFile(filepath.Join(dir, ECursorHooksOffFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	local.ensureHooks(settings, logf)
	local.EnsureHooksForLaunch(settings, logf)
	if _, err := os.Stat(hooksFile); !os.IsNotExist(err) {
		t.Fatal("wrote the hooks with the opt-out file there")
	}
	if err := os.Remove(filepath.Join(dir, ECursorHooksOffFile)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(SetHookBuildForTest(func(context.Context, string) (string, error) { return "v1", nil }))
	local.ensureHooks(settings, logf)
	if st, _ := ECursorHooksState(hooksFile, ECursorHooksWanted("/opt/personad", dir, home)); st != "installed" {
		t.Fatalf("state = %s", st)
	}
}

// A configured Cursor launcher enables asynchronous installation; another CLI's launcher does not. The wait group is
// owned by Local so node shutdown and tests can wait for the actual writer.
func TestLocalHooksLauncherInventoryAndWait(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".persona")
	if err := os.MkdirAll(filepath.Join(home, ".cursor"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_CURSOR_HOME", "")
	t.Cleanup(SetHookBuildForTest(func(context.Context, string) (string, error) { return "v1", nil }))
	local := &Local{}
	settings := NewHooksSettings(home, dir, "/opt/personad", false, nil, nil)

	wait := local.EnsureHooksAsync(settings, nil)
	wait()
	if _, err := os.Stat(HooksFile(home)); !os.IsNotExist(err) {
		t.Fatal("enabled history and no Cursor launcher wrote hooks")
	}

	settings = NewHooksSettings(home, dir, "/opt/personad", false, testLauncherCatalog{{Agent: "claude"}}, nil)
	wait = local.EnsureHooksAsync(settings, nil)
	wait()
	if _, err := os.Stat(HooksFile(home)); !os.IsNotExist(err) {
		t.Fatal("a non-Cursor launcher installed Cursor hooks")
	}

	settings = NewHooksSettings(home, dir, "/opt/personad", false, testLauncherCatalog{{Agent: cursorAgent}}, nil)
	wait = local.EnsureHooksAsync(settings, nil)
	wait()
	if st, _ := ECursorHooksState(HooksFile(home), ECursorHooksWanted("/opt/personad", dir, home)); st != "installed" {
		t.Fatalf("state after Cursor launcher = %q", st)
	}
}

type testLauncherCatalog []proto.ManagedLauncher

func (c testLauncherCatalog) CatalogEntries() []proto.ManagedLauncher { return c }
