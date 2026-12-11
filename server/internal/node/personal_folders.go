package node

import (
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// listGOOS is the platform the session list's personal-folder rule applies on (tests replace it).
var listGOOS = runtime.GOOS

// inPersonalFolder reports whether path lies inside one of the folders macOS asks the user about before a program reads
// them (Desktop, Documents, Downloads; protectedDirs in files.go). It is purely lexical: it never touches the
// filesystem, so asking it cannot itself reach the folder. macOS volumes are case-insensitive by default, so the
// folder name is compared that way.
func inPersonalFolder(goos, home, path string) bool {
	if goos != "darwin" || home == "" || path == "" || !filepath.IsAbs(home) || !filepath.IsAbs(path) {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(home), filepath.Clean(path))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	top, _, _ := strings.Cut(rel, string(filepath.Separator))
	for name := range protectedDirs {
		if strings.EqualFold(top, name) {
			return true
		}
	}
	return false
}

// enrichListedWorkspace runs fill, the optional workspace and Git enrichment of a listed row, unless the row is an
// offline conversation whose folder is a macOS personal folder (#29180). The list is built every second; for such a
// row the enrichment would be Persona reading that folder in the background although nobody opened it, which can
// need the user's consent or wait on a consent dialog. The row instead keeps what it already carries plus what
// earlier reads left in the caches (a live session in the same folder refreshes them), and no new read starts.
// Live rows, other folders and other platforms are enriched as before; opening a folder or a file still goes
// through the normal paths, where macOS asks the user as usual.
func (n *Node) enrichListedWorkspace(s *proto.Session, live bool, fill func()) {
	if live || (s.Status != proto.StatusOffline && s.Status != proto.StatusInterrupted) ||
		!inPersonalFolder(listGOOS, n.home, n.resolvePath(s.Cwd, "")) {
		fill()
		return
	}
	s.WorkspaceCwd = n.cachedSessionWorkspaceCwd(s.Cwd)
	fillGitPlaceFrom(s, (*gitPlaceCache).peek)
}
