package desktop

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
)

const (
	testSID_A           = "0d000000-0000-4000-8000-00000000000a"
	testSID_B           = "0d000000-0000-4000-8000-00000000000b"
	offlineDesktopLocal = "cccccccc-0000-4000-8000-000000000001"
)

func physicalTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

type fakeCodexSources struct {
	home     string
	homes    []string
	projects map[string]appdb.CodexAppProject
	order    []string
	err      error
	readable bool
	budget   time.Duration
}

func (f *fakeCodexSources) CodexHomeInventory() (string, []string, time.Duration) {
	budget := f.budget
	if f.budget != 0 {
		budget = f.budget
	} else {
		budget = time.Second
	}
	return f.home, f.homes, budget
}
func (f *fakeCodexSources) ReadCodexProjects(string, time.Time) (bool, map[string]appdb.CodexAppProject, []string, error) {
	return f.readable, f.projects, f.order, f.err
}

type fakeDesktopPorts struct {
	blocked   map[string]bool
	launchers map[string]launcherResult
}

type launcherResult struct {
	launcher  string
	configDir string
	ok        bool
}

func (f *fakeDesktopPorts) CwdBlocked(root string) bool { return f.blocked[root] }
func (f *fakeDesktopPorts) ResolveCwd(cwd string) string {
	if !filepath.IsAbs(cwd) {
		return ""
	}
	real, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return ""
	}
	info, err := os.Stat(real)
	if err != nil || !info.IsDir() {
		return ""
	}
	return real
}
func (f *fakeDesktopPorts) SessionLauncher(id string) (string, string, bool) {
	r := f.launchers[id]
	return r.launcher, r.configDir, r.ok
}

func newTestService(home string, scoped, opens bool, codex CodexSources, ports DesktopPorts) *Service {
	if codex == nil {
		codex = &fakeCodexSources{home: filepath.Join(home, ".codex"), readable: true}
	}
	if ports == nil {
		ports = &fakeDesktopPorts{blocked: map[string]bool{}, launchers: map[string]launcherResult{}}
	}
	return New(home, scoped, opens, codex, ports)
}
