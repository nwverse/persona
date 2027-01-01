package paths

import (
	"path/filepath"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/node/machineops"
	filelocal "github.com/nwverse/persona/server/internal/node/machineops/local"
)

type configHome string

func (h configHome) AgentConfigDirs() ([]string, []string, []string) {
	return []string{filepath.Join(string(h), ".claude")}, []string{filepath.Join(string(h), ".codex")}, nil
}

func testGuard(home string) Guard {
	return New(home, filepath.Join(home, ".persona"), new(machineops.DataDirs), new(machineops.WorkRoots), new(atomic.Pointer[string]),
		configHome(home),
		func(_, _ string, err error) error { return err })
}

// Exercise real file operations. No Git ignore data or watches are needed in these temporary homes.
type listing struct{ Guard }

func (listing) MarkIgnored(string, []filelocal.DirEntry) {}
func testFiles(g Guard) *filelocal.Files                 { return filelocal.NewFiles(g, g, listing{g}, nil) }
