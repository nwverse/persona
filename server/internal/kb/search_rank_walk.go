package kb

import (
	"cmp"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// Reuse physical paths while a local archive has no verified index
// directory. No file contents, visibility decisions or matches live here.
// The same walk lock owns listings, the watch and their combined charge.
type rankedDirectory struct {
	root            os.FileInfo
	watch           *searchWatch
	order           searchOrder
	kind            string
	messages        bool
	mutation, epoch uint64
	bytes           int64
}

func (r *rankedDirectory) current(store *Store) bool {
	if r.mutation != store.MutationVersion() || r.epoch != store.search.purgeEpoch.Load() {
		return false
	}
	root, err := os.Stat(store.Dir)
	return err == nil && os.SameFile(root, r.root) && r.watch.change == 0 && r.watch.drain(make(map[string]bool)) && r.watch.change == 0
}

func (c *findCache) keepRankedLocked(r *rankedDirectory) bool {
	// Listing arrays are already charged. Only the order, watch and root
	// information are additional. Never evict a listing to pay for this view.
	o := r.order
	r.bytes = findWalkFixedBytes + int64(r.watch.bytes+len(r.kind)) + int64(cap(o.files)+cap(o.days)+cap(o.moments))*8
	prior := c.dirBytes + c.walkBytes
	want := prior + r.bytes
	if want > c.dirsLimit() {
		return false
	}
	if c.dirCharge.reserve(cacheDirs, want) != want {
		c.dirCharge.reserve(cacheDirs, prior)
		return false
	}
	c.ranked = r
	c.walkBytes += r.bytes
	return true
}

func (c *findCache) rankedOrderLocked(ctx context.Context, store *Store, kind string, messages bool, use *directoryUse) (searchOrder, bool) {
	r := c.ranked
	if r == nil {
		return searchOrder{}, false
	}
	if !r.current(store) {
		r.watch.close()
		c.ranked = nil
		c.walkBytes -= r.bytes
		c.dirCharge.reserve(cacheDirs, c.dirBytes+c.walkBytes)
		return searchOrder{}, false
	}
	if r.kind != kind || r.messages != messages {
		return searchOrder{}, false
	}
	// Only a top-level request can report a lost watch as incomplete. Check
	// the same revision after scanning, without holding the lock during I/O.
	if use.checkWalk == nil {
		use.checkWalk = func() bool {
			if !lockMutexContext(ctx, &c.walkMu) {
				return false
			}
			defer c.walkMu.Unlock()
			return c.ranked == r && r.current(store)
		}
	}
	return r.order, true
}

func newRankedDirectory(store *Store, kind string, messages bool) *rankedDirectory {
	w := newSearchWatch(store.Dir)
	if w == nil {
		return nil
	}
	// Do not let a replaced symlink redirect a warm order to another tree.
	root, err := filepath.EvalSymlinks(store.Dir)
	if err == nil && root == filepath.Clean(store.Dir) {
		if info, err := os.Stat(root); err == nil {
			return &rankedDirectory{root: info, watch: w, kind: strings.Clone(kind), messages: messages, mutation: store.MutationVersion(), epoch: store.search.purgeEpoch.Load()}
		}
	}
	w.close()
	return nil
}

// rankedFiles only needs directories that can contain kbSearchAllowed
// paths. Probe siblings together, sharing the regular walk's stat cache.
// Unlike the legacy walk it need not preserve a depth-first result order.
func (e *Engine) rankedFiles(kind string, messages bool) searchOrder {
	return e.rankedFilesContext(context.Background(), kind, messages)
}

// rankedFilesContext is rankedFiles with cancellation between directory probes. The shared walk lock is held only
// by this walk; a canceled probe releases it at the current depth instead of finishing the whole tree.
func (e *Engine) rankedFilesContext(ctx context.Context, kind string, messages bool) searchOrder {
	var o searchOrder
	c := &e.find
	if !lockMutexContext(ctx, &c.walkMu) {
		return o
	}
	defer c.walkMu.Unlock()
	// Install a watch only after a complete, cacheable walk. Filesystems
	// without reliable local events keep the ordinary stat-based traversal.
	stable := c.ranked == nil && !c.incomplete && c.dirs[e.Store.Dir] != nil
	c.beginWalkLocked()
	var view *rankedDirectory
	use, _ := ctx.Value(directoryUseKey{}).(*directoryUse)
	if use != nil && allowDirectory(ctx) && use.directory == nil {
		if o, ok := c.rankedOrderLocked(ctx, e.Store, kind, messages, use); ok {
			return o
		}
		if stable && e.Store.search.directory.Load() == nil {
			view = newRankedDirectory(e.Store, kind, messages)
			if view != nil {
				defer func(v *rankedDirectory) {
					if c.ranked != v {
						v.watch.close()
					}
				}(view)
			}
		}
	}
	workers := min(8, runtime.GOMAXPROCS(0))
	dirs := []*dirEnt{{}}
	for depth := 0; len(dirs) > 0; depth++ {
		if ctx.Err() != nil {
			return o
		}
		listings := make([]*dirListing, len(dirs))
		paths := make([]string, len(dirs))
		if view != nil {
			for i, d := range dirs {
				if ctx.Err() != nil {
					return o
				}
				paths[i] = d.fullPath(e.Store.Dir)
				if !view.watch.add(paths[i], d.rel) {
					view = nil
					break
				}
			}
		}
		each(len(dirs), workers, func(i int) {
			if ctx.Err() != nil {
				return
			}
			d := dirs[i]
			if paths[i] == "" {
				paths[i] = d.fullPath(e.Store.Dir)
			}
			listings[i] = c.probeDir(paths[i], d.rel)
		})
		if ctx.Err() != nil {
			return o
		}
		var next []*dirEnt
		for i, l := range listings {
			if c.keepDir(paths[i], l) {
				c.walked = false
			}
			for j := range l.ents {
				d := &l.ents[j]
				switch {
				case d.dir:
					if searchSubdir(d, depth, kind, messages) {
						next = append(next, d)
					}
				case d.day:
					if messages && d.kind() == KindChat {
						o.days = append(o.days, d)
					}
				case d.moment:
					if kind == "" && strings.HasSuffix(d.name, ".md") {
						o.moments = append(o.moments, d)
					}
				case d.file:
					o.files = append(o.files, d)
				}
			}
		}
		dirs = next
	}
	// A mixed walk with messages visits all searchable directories. A
	// scoped walk must not evict the unrelated kinds it did not visit.
	if kind == "" && messages {
		if c.pruneDirsLocked(c.walkGen) {
			c.walked = false
		}
	}
	slices.SortFunc(o.days, func(a, b *dirEnt) int {
		if a.name != b.name {
			return cmp.Compare(b.name, a.name)
		}
		return cmp.Compare(a.rel, b.rel)
	})
	if view != nil && !c.incomplete && ctx.Err() == nil && view.current(e.Store) {
		view.order = o
		c.keepRankedLocked(view)
	}
	return o
}

func searchSubdir(d *dirEnt, depth int, kind string, messages bool) bool {
	if strings.HasPrefix(d.name, ".") || d.name == "attachments" {
		return false
	}
	root, _, _ := strings.Cut(d.rel, "/")
	switch depth {
	case 0:
		if kind != "" && root != kind {
			return false
		}
		switch root {
		case KindDoc, KindMeeting, KindEvent, KindProject, KindTopic, KindPerson, KindChat, KindRecording, "moments":
			return true
		}
	case 1:
		switch root {
		case KindProject, KindTopic, KindPerson, KindChat, KindRecording:
			return true
		case "moments":
			return d.name == "posts"
		}
	case 2:
		return (messages && root == KindChat && d.name == "messages") ||
			(root == KindProject && d.name == projectLogArchiveDir)
	}
	return false
}
