package codexdesktop

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
)

type codexAppFixtureInfo fs.FileMode

func (m codexAppFixtureInfo) Name() string       { return "" }
func (m codexAppFixtureInfo) Size() int64        { return 0 }
func (m codexAppFixtureInfo) Mode() fs.FileMode  { return fs.FileMode(m) }
func (m codexAppFixtureInfo) ModTime() time.Time { return time.Time{} }
func (m codexAppFixtureInfo) IsDir() bool        { return m.Mode().IsDir() }
func (m codexAppFixtureInfo) Sys() any           { return nil }

func TestCodexAppMacCLIPaths(t *testing.T) {
	paths := []string{
		"/Applications/Codex.app/Contents/Resources/codex",
		"/Applications/Codex.app/Contents/Resources/codex-cli/bin/codex",
		"/Applications/ChatGPT.app/Contents/Resources/codex-cli/bin/codex",
		"/Applications/ChatGPT.app/Contents/Resources/codex",
	}
	executable := codexAppFixtureInfo(0o700)
	directory := codexAppFixtureInfo(fs.ModeDir | 0o755)
	for first := range paths {
		stat := func(path string) (os.FileInfo, error) {
			path = filepath.ToSlash(path)
			if path == "/Applications/Codex.app" || path == "/Applications/ChatGPT.app" {
				return directory, nil
			}
			for _, installed := range paths[first:] {
				if path == installed {
					return executable, nil
				}
			}
			return nil, os.ErrNotExist
		}
		if got := codexstart.MacCLIs(stat); len(got) == 0 || got[0] != filepath.FromSlash(paths[first]) {
			t.Fatalf("first installed %s: got %v", paths[first], got)
		}
	}
	if got := codexstart.MacCLIs(func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }); len(got) != 0 {
		t.Fatalf("absent bundles: %v", got)
	}
	if got := codexstart.MacCLIs(func(string) (os.FileInfo, error) { return executable, nil }); len(got) != 0 {
		t.Fatalf("a file was accepted as an app bundle: %v", got)
	}
}
