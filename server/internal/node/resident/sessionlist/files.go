package sessionlist

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/nodekit"
)

// Files is the filesystem evidence one session-list rebuild shares across every source: resolved paths, stats,
// directory reads and the poll caches. The list is rebuilt every second; with a few hundred rollouts each thread used
// to resolve its directory's symlinks and stat its rollout several times. The shared evidence is looked up once for
// the whole rebuild, while the node's longer-lived caches serve polling. A nil round looks everything up each time.
type Files struct {
	evalPath  func(string) (string, error)
	stats     map[string]codexStat // exact path → file metadata or lookup error for this rebuild
	statPath  func(string) (os.FileInfo, error)
	lstatPath func(string) (os.FileInfo, error)
	real      map[string]string // path → realPath
	links     map[string]listPathLinks
	// pollExists is the node-wide existence cache used by polling passes; nil for fresh checks.
	pollExists   *nodekit.PollExistsCache
	pollExistsAt time.Time
	pollDirNames *nodekit.PollDirNamesCache
	readDirNames func(string) ([]string, error)
	diskNames    localpath.DiskNames
}

type codexStat struct {
	info os.FileInfo
	err  error
}

type listPathLinks struct {
	real string
	err  error
}

func (p *Files) RealPath(path string) string {
	if p == nil {
		return localpath.ResolveExisting(path, filepath.EvalSymlinks)
	}
	real, ok := p.real[path]
	if !ok {
		real = localpath.ResolveExisting(path, p.EvalSymlinks)
		p.real[path] = real
	}
	return real
}

// Share the filesystem result without sharing the callers' different fallbacks for missing paths.
func (p *Files) EvalSymlinks(path string) (string, error) {
	if p == nil {
		return filepath.EvalSymlinks(path)
	}
	links, ok := p.links[path]
	if !ok {
		links.real, links.err = p.evalPath(path)
		if p.links == nil {
			p.links = make(map[string]listPathLinks)
		}
		p.links[path] = links
	}
	return links.real, links.err
}

func (p *Files) Stat(path string) (os.FileInfo, error) {
	if p == nil {
		return os.Stat(path)
	}
	st, ok := p.stats[path]
	if !ok {
		st.info, st.err = p.statPath(path)
		p.stats[path] = st
	}
	return st.info, st.err
}

// pathPresence reports the directory bit and any lookup error. The rollout and App history lookups accept any
// successful stat, while a known transcript path must be a non-directory.
func (p *Files) PathPresence(path string) (isDir bool, err error) {
	if p != nil && p.pollExists != nil {
		if _, seen := p.stats[path]; !seen {
			dir, missing := p.settledPollParent(path)
			if missing {
				return false, os.ErrNotExist
			}
			if dir != nil {
				return p.pollExists.PathPresence(path, dir, p.pollExistsAt, p.lstatPath, p.Stat, func(info os.FileInfo) {
					p.stats[path] = codexStat{info: info}
				})
			}
		}
	}
	info, err := p.Stat(path)
	return err == nil && info.IsDir(), err
}

// settledPollParent returns a directory eligible for caching, or reports a missing parent for this pass alone.
func (p *Files) settledPollParent(path string) (os.FileInfo, bool) {
	// Splitting a relative or unclean path could check a different directory than the kernel would traverse.
	if !nodekit.CleanAbsolutePollPath(path) {
		return nil, false
	}
	dir, err := p.Stat(nodekit.PollParentDir(path))
	if err != nil || !dir.IsDir() {
		return nil, errors.Is(err, os.ErrNotExist)
	}
	if !nodekit.SettledFileInfo(dir, p.pollExistsAt) {
		return nil, false
	}
	return dir, false
}

// archiveStat returns FileInfo for a compressed Codex rollout archive (.jsonl.zst), reusing settled regular-file
// metadata from pollExists across polling passes while falling back to pass.Stat for plain .jsonl and unsettled paths.
func (p *Files) ArchiveStat(path string) (os.FileInfo, error) {
	if p == nil || p.pollExists == nil || !strings.HasSuffix(path, ".jsonl.zst") {
		return p.Stat(path)
	}
	if st, seen := p.stats[path]; seen {
		return st.info, st.err
	}
	dir, missing := p.settledPollParent(path)
	if missing {
		p.stats[path] = codexStat{err: os.ErrNotExist}
		return nil, os.ErrNotExist
	}
	if dir != nil {
		info, err := p.pollExists.ArchiveStat(path, dir, p.pollExistsAt, p.lstatPath, p.Stat)
		if info != nil || errors.Is(err, os.ErrNotExist) {
			p.stats[path] = codexStat{info: info, err: err}
		}
		return info, err
	}
	return p.Stat(path)
}

// dirNames lists sorted entry names, including any read before an error. Treat the returned slice as read-only.
// Directory stamps can validate the list of names only. File metadata and contents need their own lookups.
func (p *Files) DirNames(dir string) ([]string, error) {
	stat, read := os.Stat, nodekit.ReadDirNames
	var cache *nodekit.PollDirNamesCache
	var at time.Time
	if p != nil && p.pollExists != nil {
		stat, read, cache, at = p.Stat, p.readDirNames, p.pollDirNames, p.pollExistsAt
	}
	return cache.DirNames(dir, at, stat, read)
}

// NewFiles makes the per-pass lookup cache. A direct lookup on a nil Files always goes to disk.
func NewFiles() *Files {
	return &Files{real: map[string]string{}, stats: map[string]codexStat{}, evalPath: filepath.EvalSymlinks, statPath: os.Stat}
}
func (p *Files) Poll(cache *nodekit.PollExistsCache, dirs *nodekit.PollDirNamesCache, at time.Time) {
	p.pollExists, p.pollExistsAt, p.pollDirNames = cache, at, dirs
	p.lstatPath, p.readDirNames = os.Lstat, nodekit.ReadDirNames
}
func (p *Files) DiskNames() *localpath.DiskNames                  { return &p.diskNames }
func (p *Files) RealPaths() map[string]string                     { return p.real }
func (p *Files) Stats() map[string]codexStat                      { return p.stats }
func (st codexStat) Err() error                                   { return st.err }
func (p *Files) NoteStatError(path string, err error)             { p.stats[path] = codexStat{err: err} }
func (p *Files) StatPath() func(string) (os.FileInfo, error)      { return p.statPath }
func (p *Files) UseStatPath(v func(string) (os.FileInfo, error))  { p.statPath = v }
func (p *Files) EvalPath() func(string) (string, error)           { return p.evalPath }
func (p *Files) UseEvalPath(v func(string) (string, error))       { p.evalPath = v }
func (p *Files) LstatPath() func(string) (os.FileInfo, error)     { return p.lstatPath }
func (p *Files) UseLstatPath(v func(string) (os.FileInfo, error)) { p.lstatPath = v }
func (p *Files) PollDirNames() *nodekit.PollDirNamesCache         { return p.pollDirNames }
func (p *Files) PollExists() *nodekit.PollExistsCache             { return p.pollExists }
func (p *Files) UsePollExists(v *nodekit.PollExistsCache)         { p.pollExists = v }
func (p *Files) PollExistsAt() time.Time                          { return p.pollExistsAt }
func (p *Files) UsePollExistsAt(v time.Time)                      { p.pollExistsAt = v }
func (p *Files) ReadDirNames() func(string) ([]string, error)     { return p.readDirNames }
func (p *Files) UseReadDirNames(v func(string) ([]string, error)) { p.readDirNames = v }
func (p *Files) UsePollDirNames(d *nodekit.PollDirNamesCache)     { p.pollDirNames = d }
