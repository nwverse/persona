package codexdesktop

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
)

// The App's chat lists with the App's sidebar on Windows paths too: a project's root and a thread's directory in
// another case are the same place.
func TestCodexDesktopProjectRootIgnoresCase(t *testing.T) {
	a := &Sidebar{projects: map[string]appdb.CodexAppProject{"p1": appdb.NewCodexAppProject("Alpha", []string{`C:\Work\Alpha`})}}
	if id, name := a.Project("t", `c:\work\alpha\sub`); id != "p1" || name != "Alpha" {
		t.Fatalf("project = %q %q", id, name)
	}
	if id, _ := a.Project("t", `C:\Work\AlphaBeta`); id != "" {
		t.Fatalf("a sibling with the same prefix is in the project: %q", id)
	}
}
