package claude

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Session-file cache tuning. The node root's claudeFileRacy/claudeFileMaxBytes constants alias
// these so the root call sites and white-box tests keep the same names.
const (
	FileRacyWindow = 2 * time.Second
	FileMaxBytes   = 64 << 10
)

// JSONNames returns the sorted *.json names among a raw directory listing (what
// filepath.Glob(dir/*.json) lists, as names).
func JSONNames(all []string) []string {
	names := make([]string, 0, len(all))
	for _, name := range all {
		if strings.HasSuffix(name, ".json") {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// ListingSettled reports whether a directory listing whose directory mtime is mod is past the
// racy window: a file added in the same tick of the file system clock would otherwise leave the
// mtime unchanged and the stale listing cached.
func ListingSettled(mod time.Time, now time.Time) bool {
	return now.Sub(mod) > FileRacyWindow
}

// sameFileIdentity reports whether two FileInfos describe the same file read: the same underlying
// file and the same mode, size and modification time. It mirrors node/nodekit.SameFileRead for the
// cache core, which cannot import the node root.
func sameFileIdentity(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Mode() == b.Mode() && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// SessionFileCacheable decides whether a decoded sessions/<pid>.json may be kept in the parse
// cache. st is the stat from the read that triggered the parse; handleInfo is the open file's own
// stat, already nil when the caller skipped the handle stat for a file inside the racy window.
// A missing handle identity, or a handle whose identity no longer matches st (a rename onto the
// path), means the file must not be cached.
func SessionFileCacheable(st, handleInfo os.FileInfo) bool {
	return handleInfo != nil && sameFileIdentity(handleInfo, st)
}

// CleanPathSet returns the cleaned directory set used by the cache prune: every directory in dirs
// is filepath.Clean'ed.
func CleanPathSet(dirs []string) map[string]bool {
	clean := make(map[string]bool, len(dirs))
	for _, d := range dirs {
		clean[filepath.Clean(d)] = true
	}
	return clean
}
