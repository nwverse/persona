package managedworkspace

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/compat"
)

func TestAgentDirectoryStateAliases(t *testing.T) {
	home := t.TempDir()
	state := filepath.Join(home, compat.StateDir)
	space := filepath.Join(state, "tracks", "example-space")
	if err := os.MkdirAll(space, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(home, ".persona")
	if err := os.Symlink(state, alias); err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(home, "alias")
	if err := os.Symlink(space, project); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{space, filepath.Join(alias, "tracks", "example-space"), project} {
		for suffix, blocked := range map[string]bool{"": true, "notes/new": true, "work": false, "work/new": false, "work-copy": true} {
			path := filepath.Join(root, suffix)
			real, err := ResolveAgentDirectory(path)
			if err != nil || ProtectedSpaceDirectory(real, state) != blocked {
				t.Errorf("%s resolved to %s, want blocked=%v, err=%v", path, real, blocked, err)
			}
		}
	}
}
