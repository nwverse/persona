package node

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

const (
	pollExistsMax    = 4096
	pollExistsSettle = 2 * time.Second
	pollExistsOn     = runtime.GOOS == "darwin" || runtime.GOOS == "linux"
)

type pollExistsEntry struct {
	dir    os.FileInfo
	exists bool
}

type pollExistsCache struct {
	mu      sync.Mutex
	entries *lru[string, pollExistsEntry]
}

func (n *Node) newPollListPass() *codexListPass {
	p := newCodexListPass()
	if pollExistsOn {
		p.pollExists = &n.pollExists
		p.pollExistsAt = time.Now()
		p.lstatPath = os.Lstat
	}
	return p
}

// pathPresence reports the directory bit and any lookup error. The rollout and App history lookups accept any
// successful stat, while a known transcript path must be a non-directory.
func (p *codexListPass) pathPresence(path string) (isDir bool, err error) {
	if p != nil && p.pollExists != nil {
		if _, seen := p.stats[path]; !seen {
			if dir := p.settledPollParent(path); dir != nil {
				return p.pollPathPresence(path, dir)
			}
		}
	}
	info, err := p.stat(path)
	return err == nil && info.IsDir(), err
}

func (p *codexListPass) settledPollParent(path string) os.FileInfo {
	// Splitting a relative or unclean path could check a different directory than the kernel would traverse.
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil
	}
	dir, err := p.stat(filepath.Dir(path))
	if err != nil || !dir.IsDir() {
		return nil
	}
	changed := fileChangeTime(dir)
	// Two changes can share a timestamp. Require the directory to have settled before the pass that observes it.
	if changed.IsZero() || p.pollExistsAt.Sub(changed) <= pollExistsSettle ||
		p.pollExistsAt.Sub(dir.ModTime()) <= pollExistsSettle {
		return nil
	}
	return dir
}

func (p *codexListPass) pollPathPresence(path string, dir os.FileInfo) (bool, error) {
	cache := p.pollExists
	cache.mu.Lock()
	var entry pollExistsEntry
	var hit bool
	if cache.entries != nil {
		entry, hit = cache.entries.get(path)
	}
	cache.mu.Unlock()
	if hit && os.SameFile(entry.dir, dir) && entry.dir.ModTime().Equal(dir.ModTime()) &&
		fileChangeTime(entry.dir).Equal(fileChangeTime(dir)) {
		if entry.exists {
			return false, nil
		}
		return false, os.ErrNotExist
	}

	// A symlink's target can appear or disappear without changing this directory. Lstat distinguishes a missing
	// entry from a dangling link, and gives the same FileInfo as Stat for an ordinary file or directory.
	info, err := p.lstatPath(path)
	switch {
	case err == nil && info.Mode()&os.ModeSymlink == 0:
		p.stats[path] = codexStat{info: info}
		if info.IsDir() {
			return true, nil
		}
	case errors.Is(err, os.ErrNotExist):
		// A missing entry is safe to reuse while its directory stamp holds.
	default:
		info, err := p.stat(path)
		return err == nil && info.IsDir(), err
	}
	cache.mu.Lock()
	if cache.entries == nil {
		cache.entries = newLRU[string, pollExistsEntry](pollExistsMax)
	}
	cache.entries.put(path, pollExistsEntry{dir: dir, exists: err == nil})
	cache.mu.Unlock()
	return false, err
}
