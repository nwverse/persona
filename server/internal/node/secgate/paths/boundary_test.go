package paths

import (
	"os"
	"path/filepath"
	"testing"

	filelocal "github.com/nwverse/persona/server/internal/node/machineops/local"
)

func TestWriteBoundaryBeforeRelocation(t *testing.T) {
	home := t.TempDir()
	g := testGuard(home)
	for _, name := range []string{".config", ".claude", ".codex"} {
		if err := g.WritableTree(filepath.Join(home, name)); err == nil {
			t.Errorf("permitted relocating %s", name)
		}
	}
	if err := g.WritableTree(filepath.Join(home, "projects")); err != nil {
		t.Fatal(err)
	}
}

func TestAgentWriteChecksStartupTargetThroughLinks(t *testing.T) {
	home := t.TempDir()
	g := testGuard(home)
	profile := filepath.Join(home, ".bashrc")
	if err := filelocal.AgentStartupWritable(profile, home, g); err == nil {
		t.Fatal("allowed replacing shell startup")
	}
	link := filepath.Join(home, "notes")
	if err := os.Symlink(profile, link); err != nil {
		t.Skip(err)
	}
	if err := filelocal.AgentStartupWritable(link, home, g); err == nil {
		t.Fatal("allowed writing through a link to shell startup")
	}
	if err := filelocal.AgentStartupWritable(filepath.Join(home, ".bashrc.notes"), home, g); err != nil {
		t.Fatal(err)
	}
}
