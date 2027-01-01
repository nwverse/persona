package codexhistory

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexrewrite"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/transcript"
)

const ScanInterval = 5 * time.Second

type rollout struct {
	ID    string
	Path  string
	Mtime time.Time
	RolloutMeta
}

type Rollout = rollout

// RolloutMeta is what a rollout's first line (session_meta) says about its thread.
type rolloutMeta struct {
	ThreadID   string
	Cwd        string
	Started    time.Time // thread creation timestamp from session_meta.timestamp (zero when absent)
	Sub        bool      // a subagent: thread_source "subagent", or a source of {"subagent": …}
	Root       string    // the conversation a subagent belongs to (session_id, else parent_thread_id); "" when not given
	ForkedFrom string    // non-subagent parent thread id from session_meta.payload.forked_from_id
	Valid      bool      // true once a complete session_meta line was parsed (never changes after)
}

type RolloutMeta = rolloutMeta

// HomeCache is one rollout home's scan (Codex: ~/.codex, a compatible CLI: the CLI-specific data directory — the same layout).
type HomeCache struct {
	mu             sync.Mutex // protects rollout data while the filesystem may be waiting for access
	holder         atomic.Pointer[rolloutLockHolder]
	at             time.Time
	completed      *Snapshot
	published      atomic.Pointer[Snapshot] // the last completed snapshot, readable without mu
	refresh        atomic.Pointer[Refresh]  // non-nil only while the holder of mu is scanning rollouts
	unavailableLog codexhome.UnavailableLogGate
	scanner        *RolloutScanner
	olderStaleZst  ArchiveCache // settled older dir -> compressed .jsonl.zst paths already past codexWindow
	lookups        LookupCache
	titles         TitleCache
}

type rolloutLockHolder struct {
	site    string
	started time.Time
}

func (c *HomeCache) Acquire(site string) {
	c.mu.Lock()
	if site == "" {
		return
	}
	c.holder.Store(&rolloutLockHolder{site: site, started: time.Now()})
}

func (c *HomeCache) TryAcquire(site string) bool {
	if !c.mu.TryLock() {
		return false
	}
	c.holder.Store(&rolloutLockHolder{site: site, started: time.Now()})
	return true
}

func (c *HomeCache) Release() {
	c.holder.Store(nil)
	c.mu.Unlock()
}

func (c *HomeCache) Holder() (string, time.Duration) {
	if holder := c.holder.Load(); holder != nil {
		return holder.site, time.Since(holder.started)
	}
	return "", 0
}

// publishCompleted runs with mu held. Readers must treat the published snapshot as immutable.
func (c *HomeCache) publishCompleted(snapshot *Snapshot) {
	c.completed = snapshot
	c.published.Store(snapshot)
}

// The slice and index are built anew each scan. Segments also include older files of a continued thread.
func (s *Snapshot) EachRollout(visit func(id, path string)) {
	for _, f := range s.Rollouts {
		visit(f.ID, f.Path)
	}
}

type snapshotView struct {
	Rollouts     []Rollout
	ByID         map[string]string
	ByForkParent map[string][]string
	Segments     []Rollout
}

type Snapshot = snapshotView

type refreshView struct {
	Started  time.Time
	Previous *Snapshot
	Titles   *TitleSnapshot
	IndexRun *codexhome.ScanRun // the home index run performing this refresh, if any
}

type Refresh = refreshView

var rolloutCaches = struct {
	sync.Mutex
	byHome   map[string]*HomeCache
	archives func() ArchiveCache
}{byHome: map[string]*HomeCache{}}

func cacheFor(home string) *HomeCache {
	c := rolloutCaches.byHome[home]
	if c == nil {
		c = &HomeCache{scanner: NewRolloutScanner(NewMetaCache(WithMetaOpen(transcript.OpenRollout)))}
		if rolloutCaches.archives != nil {
			c.olderStaleZst = rolloutCaches.archives()
		}
		rolloutCaches.byHome[home] = c
	}
	return c
}

// rolloutCacheFor takes the shared map lock only to look up a home. Filesystem work uses that home's lock.
func CacheFor(home string) *HomeCache {
	rolloutCaches.Lock()
	defer rolloutCaches.Unlock()
	return cacheFor(home)
}

// tryLockRolloutCache returns the locked cache or a completed snapshot for this list pass.
func (c *HomeCache) AcquireSnapshot(home string, pass *Pass, site string) (*HomeCache, *Snapshot) {
	if pass == nil {
		c.Acquire(site)
		return c, nil
	}
	if pass.HomeUnavailable(home) {
		return nil, nil
	}
	if snapshot := pass.RolloutSnapshots[home]; snapshot != nil {
		return nil, snapshot
	}
	if c.TryAcquire(site) {
		return c, nil
	}
	return nil, c.OnContention(home, pass)
}

// useRolloutSnapshotOnContention handles a failed TryLock without joining the holder's work.
func (c *HomeCache) OnContention(home string, pass *Pass) *Snapshot {
	if pass == nil {
		return nil
	}
	holder, held := c.Holder()
	refresh := c.refresh.Load()
	failure := pass.UseRolloutRefresh(home, refresh)
	if failure.Reason() == "" {
		return refresh.Previous
	}
	// The mutex can be held before its holder is recorded or after the record is cleared.
	if refresh == nil {
		if snapshot := c.published.Load(); snapshot != nil && pass.Index.CanUseSnapshotForBusyCache(home, held) {
			pass.PinRolloutSnapshot(home, snapshot, c.titles.Published())
			return snapshot
		}
	}
	failure = failure.WithLock(holder, held)
	pass.MarkHomeUnavailable(home, failure)
	return nil
}

// rollouts lists a home's rollouts written in the last two weeks, newest first; cached for 5s. A rollout lives in the
// directory of the day its thread started (<home>/sessions/YYYY/MM/DD) and grows there for as long as the thread is
// resumed: one started six weeks earlier and in use every day was not found at all (2026-10-31), so the older days
// are listed too, once a minute, and kept when written lately. Every older rollout is still looked at on each refresh,
// so a thread resumed after weeks shows within 5 seconds.
func Rollouts(home string) []Rollout {
	list, _ := RolloutsIn(home, nil)
	return list
}

func RolloutsIn(home string, pass *Pass) ([]Rollout, bool) {
	list, _, ok := ScanRollouts(home, pass, nil)
	return list, ok
}

func ScanRollouts(home string, pass *Pass, indexRun *codexhome.ScanRun) ([]Rollout, map[string]string, bool) {
	snap, ok := ScanRolloutsSnapshot(home, pass, indexRun)
	if !ok || snap == nil {
		return nil, nil, false
	}
	return snap.Rollouts, snap.ByID, true
}

func ScanRolloutsSnapshot(home string, pass *Pass, indexRun *codexhome.ScanRun) (*Snapshot, bool) {
	c, snapshot := CacheFor(home).AcquireSnapshot(home, pass, "scanRollouts")
	if snapshot != nil {
		return snapshot, true
	}
	if c == nil {
		return nil, false
	}
	defer c.Release()
	now := time.Now()
	if c.completed != nil && now.Sub(c.at) < ScanInterval {
		return c.completed, true
	}
	c.refresh.Store(&Refresh{Started: now, Previous: c.completed, Titles: c.titles.Published(), IndexRun: indexRun})
	defer c.refresh.Store(nil)
	var look *MissLook
	dirs := MissDirs(home, now, OpaqueWindow)
	recentDirs := dirs[:len(dirs)-1] // the last directory holds archived sessions
	var staleZst StalePass
	if c.olderStaleZst != nil {
		staleZst = c.olderStaleZst.Begin(now, OpaqueWindow)
	}
	index := c.scanner.Scan(
		home, now, OpaqueWindow, time.Minute, 2*time.Second,
		recentDirs,
		filepath.Glob, RolloutRefreshGlob, codexrewrite.RolloutID, staleZst,
		func() { look = NewMissLookIn(home, nil, false) }, // before listing: a rollout written meanwhile moves a directory past this stamp
		func(all []string, olderDirs map[string]bool) {
			if c.olderStaleZst != nil {
				c.olderStaleZst.Prune(olderDirs)
			}
			c.lookups.Relist(all, look.at, UnchangedStamp(look.Stamp, DirectoryStamps(look.dirs, nil)), look.settled(), codexrewrite.RolloutID)
		},
	)
	out := make([]Rollout, 0, len(index.Rollouts))
	for _, r := range index.Rollouts {
		out = append(out, Rollout{ID: r.ID, Path: r.Path, Mtime: r.Mtime, RolloutMeta: nodeRolloutMeta(r.Meta)})
	}
	segments := make([]Rollout, 0, len(index.Segments))
	for _, r := range index.Segments {
		segments = append(segments, Rollout{ID: r.ID, Path: r.Path, Mtime: r.Mtime, RolloutMeta: nodeRolloutMeta(r.Meta)})
	}
	c.at = now
	snap := &Snapshot{Rollouts: out, ByID: index.ByID, ByForkParent: index.ByForkParent, Segments: segments}
	c.publishCompleted(snap)
	return snap, true
}

var RolloutRefreshGlob = filepath.Glob

// rolloutSegments is every rollout file rollouts lists (written in the last two weeks), each segment of a continued
// thread too, newest first: the token usage meter reads them all (usage_adapters.go), the session list a thread's
// newest.
func RolloutSegments(home string) []Rollout {
	Rollouts(home)
	c := CacheFor(home)
	c.Acquire("rolloutSegments")
	defer c.Release()
	if c.completed == nil {
		return nil
	}
	return slices.Clone(c.completed.Segments)
}

// readRolloutMeta reads a rollout's first line (session_meta, tens of KB of instructions); whole says that line was all
// written, and only then is what it says worth keeping. Codex 0.167 creates the file empty and writes the line 8–19 ms
// later: a meta read in between and kept left the thread without a directory for good, and a start in that directory
// never found its thread (#2351).
func ReadRolloutMeta(path string) (m RolloutMeta, whole bool) {
	meta, whole := ReadSessionMeta(path, transcript.OpenRollout)
	return nodeRolloutMeta(meta), whole
}

// nodeRolloutMeta adapts the shared library value to the root's embedded
// record, whose fields dozens of node call sites read directly.
func nodeRolloutMeta(m Meta) RolloutMeta {
	return RolloutMeta{
		ThreadID:   m.ThreadID(),
		Cwd:        m.Cwd(),
		Started:    m.StartedAt(),
		Sub:        m.Subagent(),
		Root:       m.Root(),
		ForkedFrom: m.ForkedFrom(),
		Valid:      m.Valid(),
	}
}

// metaOf is a rollout's session_meta, read once it is all written (rollouts older than the scan window are read on
// demand).
func MetaOf(home, path string) RolloutMeta {
	m, _ := MetaOfIn(home, path, nil)
	return m
}

func MetaOfIn(home, path string, pass *Pass) (RolloutMeta, bool) {
	cache := CacheFor(home)
	metas := cache.scanner.Metas()
	c, snapshot := cache.AcquireSnapshot(home, pass, "metaOfIn.lookup")
	if snapshot != nil {
		m, ok := metas.Get(path)
		if !m.Valid() {
			return RolloutMeta{}, ok
		}
		return nodeRolloutMeta(m), true
	}
	if c == nil {
		return RolloutMeta{}, false
	}
	m, cached := metas.Get(path)
	c.Release()
	if cached && m.Valid() {
		return nodeRolloutMeta(m), true
	}
	st, statErr := pass.stat()(path)
	if statErr != nil || !st.Mode().IsRegular() {
		return RolloutMeta{}, true
	}
	if cached && m.Fresh(st.Size(), st.ModTime()) {
		return RolloutMeta{}, true
	}
	m, whole := metas.ReadMeta(path)
	if whole && m.Valid() {
		if c, _ := cache.AcquireSnapshot(home, pass, "metaOfIn.keepMeta"); c != nil {
			metas.Keep(path, m)
			c.Release()
		}
	} else {
		if c, _ := cache.AcquireSnapshot(home, pass, "metaOfIn.keepNegative"); c != nil {
			if cur, exists := metas.Get(path); !exists || !cur.Valid() {
				metas.KeepNegative(path, st.Size(), st.ModTime())
			}
			c.Release()
		}
	}
	return nodeRolloutMeta(m), true
}

func RolloutThreadID(home, path string) string { return RolloutThreadIDIn(home, path, nil) }

func RolloutThreadIDIn(home, path string, pass *Pass) string {
	m, ok := MetaOfIn(home, path, pass)
	if !ok {
		return ""
	}
	if m.ThreadID != "" {
		return m.ThreadID
	}
	if id := codexrewrite.RolloutID(path); id != "" && strings.HasSuffix(strings.TrimSuffix(path, ".zst"), id+".jsonl") {
		return id
	}
	return ""
}

// mainThread maps a subagent's thread to the conversation it belongs to; any other thread maps to itself.
func MainThread(home, id string) string {
	thread, _ := MainThreadRollout(home, id)
	return thread
}

func MainThreadRollout(home, id string) (string, string) {
	p := RolloutPath(home, id)
	if p == "" {
		return id, ""
	}
	if m := MetaOf(home, p); m.Sub && m.Root != "" {
		if root := RolloutPath(home, m.Root); root != "" {
			return m.Root, root
		}
	}
	return id, p
}

// rolloutGlob is what rolloutPath globs with (a test counts the globs).
var RolloutGlob = filepath.Glob

// rolloutPath finds a session's rollout under a home by id.
func RolloutPath(home, id string) string { return RolloutPathIn(home, id, nil) }

func RolloutPathIn(home, id string, pass *Pass) string {
	_, byID, ok := ScanRollouts(home, pass, nil)
	if !ok {
		return ""
	}
	if p := byID[id]; p != "" && fileExistsIn(p, pass.stat()) {
		return p
	}
	if !nodeclient.ValidSessionID(id) || pass.RefreshingRollouts(home) {
		return ""
	}
	look := pass.missLook(home)
	if look == nil {
		return ""
	}
	c, _ := CacheFor(home).AcquireSnapshot(home, pass, "rolloutPathIn")
	if c == nil {
		return ""
	}
	cached := c.lookups.Lookup(id, look.at)
	c.Release()
	return ResolvePath(
		home, id, look.Stamp, cached,
		func() bool { return pass.HomeUnavailable(home) || pass.RefreshingRollouts(home) },
		func(dirs []string, usePass bool) []int64 {
			if usePass {
				return DirectoryStamps(dirs, pass.stat())
			}
			return DirectoryStamps(dirs, nil)
		},
		func(paths []string) []string { return rolloutMatchesIn(home, id, paths, pass) },
		func(matches []string) string { return newestBy(matches, pass.stat())[0] },
		look.recentNames,
		RolloutGlob,
		func(matches []string) []string {
			return slices.DeleteFunc(matches, func(path string) bool {
				return codexrewrite.RolloutID(path) == "" || RolloutThreadIDIn(home, path, pass) != id
			})
		},
		func(matches []string) { look.keepHit(id, matches) },
		func() { look.keepMiss(id) },
		look.dirs,
	)
}

// rolloutMatchesIn revalidates cached paths without holding rolloutCaches' lock: rolloutThreadIDIn's metadata cache takes
// that lock itself. A vanished file or a header that no longer names id is not a hit, and forces a fresh glob.
func rolloutMatchesIn(home, id string, paths []string, pass *Pass) []string {
	matches := make([]string, 0, len(paths))
	for _, path := range paths {
		if pass.HomeUnavailable(home) {
			return nil
		}
		if fileExistsIn(path, pass.stat()) && RolloutThreadIDIn(home, path, pass) == id {
			matches = append(matches, path)
		}
	}
	return matches
}

// missLook is one look at the directories a new rollout appears in (missDirs): their missStamp, when it was taken and,
// once asked for, the rollout names in them.
type missLook struct {
	home  string
	at    time.Time
	dirs  []string
	Stamp []int64
	names *string
	pass  *Pass
}

type MissLook = missLook

func NewMissLookIn(home string, pass *Pass, refresh bool) *MissLook {
	now := time.Now()
	dirs := MissDirs(home, now, OpaqueWindow)
	// A renewed look after a relist or timeout needs fresh stamps, as do the checks after globbing.
	stamps := pass.stat()
	if refresh {
		stamps = os.Stat
	}
	if _, err := stamps(home); errors.Is(err, os.ErrNotExist) {
		return &MissLook{home: home, at: now, dirs: dirs, Stamp: make([]int64, len(dirs)), pass: pass}
	}
	return &MissLook{home: home, at: now, dirs: dirs, Stamp: DirectoryStamps(dirs, stamps), pass: pass}
}

func (l *MissLook) settled() bool { return slices.Max(l.Stamp) < l.at.Add(-time.Second).UnixNano() }

func relistedSinceIn(home string, at time.Time, pass *Pass) (bool, bool) {
	c, _ := CacheFor(home).AcquireSnapshot(home, pass, "relistedSinceIn")
	if c == nil {
		return false, false
	}
	defer c.Release()
	return c.lookups.RelistedSince(at), true
}

func (l *MissLook) keepHit(id string, paths []string) {
	if l.pass.RefreshingRollouts(l.home) || !l.settled() {
		return
	}
	dirs := MatchDirs(paths)
	dirStamp := DirectoryStamps(dirs, nil)
	if slices.Max(dirStamp) >= l.at.Add(-time.Second).UnixNano() {
		return
	}
	c, _ := CacheFor(l.home).AcquireSnapshot(l.home, l.pass, "missLook.keepHit")
	if c == nil {
		return
	}
	defer c.Release()
	c.lookups.KeepHit(id, l.at, paths, dirs, l.Stamp, dirStamp)
}

func (l *MissLook) keepMiss(id string) {
	if !l.settled() {
		return
	}
	c, _ := CacheFor(l.home).AcquireSnapshot(l.home, l.pass, "missLook.keepMiss")
	if c == nil {
		return
	}
	defer c.Release()
	c.lookups.KeepMiss(id, l.at, l.Stamp)
}

func (l *MissLook) recentNames() string {
	if l.names != nil {
		return *l.names
	}
	cache := CacheFor(l.home)
	c, _ := cache.AcquireSnapshot(l.home, l.pass, "missLook.recentNames.lookup")
	if c == nil {
		return ""
	}
	names, ok := c.lookups.RecentNames(l.Stamp)
	c.Release()
	if !ok {
		var paths []string
		for _, dir := range l.dirs {
			found, _ := RolloutGlob(filepath.Join(dir, "rollout-*.jsonl*"))
			paths = append(paths, found...)
		}
		names = RolloutNames(paths)
		if l.settled() && slices.Equal(DirectoryStamps(l.dirs, nil), l.Stamp) {
			if c, _ := cache.AcquireSnapshot(l.home, l.pass, "missLook.recentNames.keep"); c != nil {
				c.lookups.SetRecentNames(names, l.Stamp)
				c.Release()
			}
		}
	}
	l.names = &names
	return names
}

func DirectoryStamps(dirs []string, pass func(string) (os.FileInfo, error)) []int64 {
	if pass == nil {
		return DirStamps(dirs, os.Stat, nil)
	}
	var parentMissing map[string]bool
	return DirStamps(dirs, pass, func(dir string) bool {
		if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
			return false
		}
		parent := filepath.Dir(dir)
		missing, checked := parentMissing[parent]
		if !checked {
			_, perr := pass(parent)
			missing = errors.Is(perr, os.ErrNotExist)
			if parentMissing == nil {
				parentMissing = make(map[string]bool, 4)
			}
			parentMissing[parent] = missing
		}
		return missing
	})
}

func fileExistsIn(path string, pass func(string) (os.FileInfo, error)) bool {
	_, err := pass(path)
	return err == nil
}

// threadTitle is the name the agent gave the thread (<home>/session_index.jsonl, last entry wins); re-read on change.
func ThreadTitle(home, id string) string {
	title, _ := ThreadTitleIn(home, id, nil)
	return title
}

func ThreadTitleIn(home, id string, pass *Pass) (string, bool) {
	if pass == nil {
		return CacheFor(home).titles.Reload(home).Title(id), true
	}
	if pass.HomeUnavailable(home) {
		return "", false
	}
	titles, ok := pass.Titles[home]
	if !ok {
		titles = CacheFor(home).titles.Published()
		pass.Titles[home] = titles
	}
	return titles.Title(id), true
}

// threadFormerlyNamed says whether session_index.jsonl gave thread id a name that passes match before its latest one:
// the thread was renamed, and a title that still shows the earlier name is that same thread's.
func ThreadFormerlyNamed(home, id string, match func(string) bool) bool {
	return CacheFor(home).titles.Reload(home).FormerlyNamed(id, match)
}

// threadsNamed lists the threads whose name passes match.
func ThreadsNamed(home string, match func(string) bool) []string {
	return CacheFor(home).titles.Reload(home).ThreadsNamed(match)
}

func (c *HomeCache) Published() *Snapshot { return c.published.Load() }
func (c *HomeCache) Refreshing() *Refresh { return c.refresh.Load() }
func (c *HomeCache) Completed() *Snapshot { return c.completed }
func (c *HomeCache) LastScan() time.Time  { return c.at }
func (c *HomeCache) Titles() *TitleCache  { return &c.titles }
func (c *HomeCache) Expire(older bool) {
	c.Acquire("invalidateCodexPaginated")
	defer c.Release()
	c.at = time.Time{}
	if older {
		c.scanner.ExpireOlder()
	}
}

// Expire invalidates only known homes. A partial refresh may cover related paths.
func Expire(home string, older bool) {
	rolloutCaches.Lock()
	var matched []*HomeCache
	for h, c := range rolloutCaches.byHome {
		if home == h || !older && (strings.HasPrefix(h, home) || strings.HasPrefix(home, h)) {
			matched = append(matched, c)
		}
	}
	rolloutCaches.Unlock()
	for _, c := range matched {
		c.Expire(older)
	}
}

// ArchiveCache supplies the platform's change-time cache for compressed
// archives. Without the optimization the scanner inspects every old file.
type ArchiveCache interface {
	Begin(time.Time, time.Duration) StalePass
	Prune(map[string]bool)
}

// UseArchiveCache installs the file system adapter for new home indexes.
func UseArchiveCache(newCache func() ArchiveCache) {
	rolloutCaches.Lock()
	defer rolloutCaches.Unlock()
	rolloutCaches.archives = newCache
}
