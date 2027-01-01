package paths

import (
	"errors"
	"fmt"
	"os"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/machineops"
	filelocal "github.com/nwverse/persona/server/internal/node/machineops/local"
	"github.com/nwverse/persona/server/internal/node/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/node/workspace"
)

// ConfigDirs supplies live launcher directories without exposing a registry or any of its locks.
type ConfigDirs interface {
	AgentConfigDirs() (claude, codex, agy []string)
}

// Guard implements the file, edit and browser path contracts. It has no lock of its own.
// The two machineops caches and the directory registries synchronize their own reads.
type Guard struct {
	home, dir          string
	dataDirs           *machineops.DataDirs
	workRoots          *machineops.WorkRoots
	assistantManagerID *atomic.Pointer[string]
	configs            ConfigDirs
	explainDenied      func(path, home string, err error) error
}

func New(home, dir string, data *machineops.DataDirs, work *machineops.WorkRoots, manager *atomic.Pointer[string], agents ConfigDirs, explain func(string, string, error) error) Guard {
	return Guard{home: home, dir: dir, dataDirs: data, workRoots: work, assistantManagerID: manager, configs: agents, explainDenied: explain}
}

// ResolveDir turns a listing request's path (empty: cwd, ~/, relative to cwd) into the clean path shown to the app and
// the real path behind it, refused when the path guard says so.
func (n Guard) ResolveDir(path, cwd string) (shown, real string, err error) {
	path = filelocal.ExpandExactPath(path, n.home, cwd)
	if path == "" {
		return "", "", fmt.Errorf("empty path")
	}
	real, err = n.RealPath(filelocal.AbsLocal(path))
	if err != nil {
		return "", "", n.explainDenied(path, n.home, err)
	}
	return path, real, nil
}

func (n Guard) Home() string               { return n.home }
func (n Guard) IsOffLimits(err error) bool { return errors.Is(err, localpath.ErrOffLimits) }
func (n Guard) OpenNoBlockInRoot(root *os.Root, name string) (*os.File, error) {
	return localpath.OpenNoBlockInRoot(root, name)
}
func (n Guard) ExplainDenied(path string, err error) error {
	return n.explainDenied(path, n.home, err)
}
func (n Guard) FileChangedError() error { return localpath.ErrFileChanged }
func (n Guard) PathKind(info os.FileInfo) string {
	return workspace.PathKindOf(info.Mode(), info.IsDir())
}
func (n Guard) ReadMissing(err error) error { return workspace.ReadMissing(err) }
func (n Guard) IsLinkLoop(err error) bool   { return errors.Is(err, localpath.ErrTooManyLinks) }
func (n Guard) InsideVisible(path string, within []string) bool {
	return workspace.InsideVisible(path, within, n.home, n.RealPath)
}
func (n Guard) FileRevision(info os.FileInfo) string { return workspace.FileRevision(info) }
func (n Guard) FileMime(path string, head []byte) string {
	return workspace.FileMime(path, head)
}
func (n Guard) MimeAt(path, at string) string         { return workspace.MimeAt(path, at) }
func (n Guard) ReadHead(file *os.File) []byte         { return workspace.ReadHead(file) }
func (n Guard) IsHome(path string) bool               { return isHome(fold(path), n.home) }
func (n Guard) RenameExclusive(from, to string) error { return workspace.RenameExclusive(from, to) }
func (n Guard) SameFileRead(a, b os.FileInfo) bool    { return localpath.SameFileRead(a, b) }
func (n Guard) IsPathGuardError(err error) bool {
	return errors.Is(err, localpath.ErrOffLimits) || errors.Is(err, ErrICloud) || errors.Is(err, localpath.ErrTooManyLinks)
}
func (n Guard) IsLinkLoopError(err error) bool {
	return errors.Is(err, localpath.ErrTooManyLinks)
}
func (n Guard) PastRevision(real string, old os.FileInfo) {
	filelocal.PastRevision(real, old)
}
func (n Guard) LogicalDriveRoots() []string { return machinefile.EnumerateLogicalDriveRoots() }
