package agy

import (
	"container/list"
	"hash/fnv"
	"sync"
	"time"

	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
)

// MetaCacheMax bounds the per-node metadata LRU: a whole session-list rebuild
// asks for every Antigravity conversation across the two data directories.
const MetaCacheMax = 1024

// watchBaselineMax, parentSubsMax and revisionMax bound the small per-node
// caches. Watch baselines and parent-subagent results keep one entry per
// conversation; revisions keep the incremental export revision.
const (
	watchBaselineMax = 256
	parentSubsMax    = 256
	revisionMax      = 256
)

// WatchBaseline is the last observed watch/page step-hash baseline.
type WatchBaseline = watchBaselineDTO

type watchBaselineDTO struct {
	History    string
	StepHashes map[int][32]byte
	FromWatch  bool
}

// paneSnapshot is the parsed export evidence and projected history cached for
// one conversation key. Weight is the decoded-memory charge used by the budget.
type paneSnapshot struct {
	Files         *agytranscript.PaneFiles
	Primary       *agytranscript.Parsed
	Full          *agytranscript.Parsed
	History       agytranscript.AgyHistory
	Weight        int64
	CkptSavedAt   time.Time
	CkptSavedSize int64
}

// localCache is an LRU map. The owning Local mutex must be held.
type localCache[K comparable, V any] struct {
	max   int
	items map[K]*list.Element
	order list.List // front: most recently used
}

type localCacheItem[K comparable, V any] struct {
	key K
	val V
}

func newLocalCache[K comparable, V any](max int) *localCache[K, V] {
	return &localCache[K, V]{max: max, items: map[K]*list.Element{}}
}

// get returns the value and marks it most recently used.
func (c *localCache[K, V]) get(k K) (V, bool) {
	el, ok := c.items[k]
	if !ok {
		var zero V
		return zero, false
	}
	c.order.MoveToFront(el)
	return el.Value.(*localCacheItem[K, V]).val, true
}

// peek returns the value without changing recency.
func (c *localCache[K, V]) peek(k K) (V, bool) {
	el, ok := c.items[k]
	if !ok {
		var zero V
		return zero, false
	}
	return el.Value.(*localCacheItem[K, V]).val, true
}

func (c *localCache[K, V]) put(k K, v V) {
	if el, ok := c.items[k]; ok {
		el.Value.(*localCacheItem[K, V]).val = v
		c.order.MoveToFront(el)
		return
	}
	c.items[k] = c.order.PushFront(&localCacheItem[K, V]{key: k, val: v})
	for c.max > 0 && c.order.Len() > c.max {
		c.removeOldest()
	}
}

func (c *localCache[K, V]) delete(k K) {
	el, ok := c.items[k]
	if !ok {
		return
	}
	c.order.Remove(el)
	delete(c.items, k)
}

func (c *localCache[K, V]) len() int { return c.order.Len() }

func (c *localCache[K, V]) removeOldest() V {
	el := c.order.Back()
	c.order.Remove(el)
	item := el.Value.(*localCacheItem[K, V])
	delete(c.items, item.key)
	return item.val
}

// readLock is the per-conversation striped transcript-read lock. It is
// decoupled from the node lock: reads may probe the disk while a stripe is held.
type readLock struct {
	locks [32]sync.Mutex
}

// For returns the stripe lock for conversation (FNV-1a 32-bit modulo 32).
func (s *readLock) For(conversation string) *sync.Mutex {
	h := fnv.New32a()
	_, _ = h.Write([]byte(conversation))
	return &s.locks[h.Sum32()%uint32(len(s.locks))]
}

// WatchBaselineFor returns the cached watch baseline for id.
func (l *Local) WatchBaselineFor(id string) (WatchBaseline, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.watchHashes == nil {
		return WatchBaseline{}, false
	}
	return l.watchHashes.get(id)
}

// RecordWatchBaseline stores a watch/page baseline. A page baseline must not
// overwrite a newer watch baseline for the same history.
func (l *Local) RecordWatchBaseline(id, history string, hashes map[int][32]byte, fromWatch bool) {
	if history == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.watchHashes == nil {
		l.watchHashes = newLocalCache[string, WatchBaseline](watchBaselineMax)
	}
	if !fromWatch {
		if cur, ok := l.watchHashes.get(id); ok && cur.FromWatch && cur.History == history {
			return
		}
	}
	l.watchHashes.put(id, WatchBaseline{History: history, StepHashes: hashes, FromWatch: fromWatch})
}

// parentSubagents returns the cached parent-to-subagent result for key.
func (l *Local) parentSubagents(key string) (ParentSubagents, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.parentSubs == nil {
		return ParentSubagents{}, false
	}
	return l.parentSubs.get(key)
}

// putParentSubagents caches a parent-to-subagent result.
func (l *Local) putParentSubagents(key string, info ParentSubagents) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.parentSubs == nil {
		l.parentSubs = newLocalCache[string, ParentSubagents](parentSubsMax)
	}
	l.parentSubs.put(key, info)
}

// revision returns the cached export revision for revisionKey.
func (l *Local) revision(revisionKey string) (agytranscript.AgyRevision, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.revisions == nil {
		return agytranscript.AgyRevision{}, false
	}
	return l.revisions.get(revisionKey)
}

// snapshot returns and touches the cached snapshot for key.
func (l *Local) snapshot(key string) (*paneSnapshot, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.snapshots == nil {
		return nil, false
	}
	return l.snapshots.get(key)
}

// snapshotPeek returns the cached snapshot without changing recency.
func (l *Local) snapshotPeek(key string) (*paneSnapshot, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.snapshots == nil {
		return nil, false
	}
	return l.snapshots.peek(key)
}

// forgetSnapshot drops a snapshot and releases its byte charge.
func (l *Local) forgetSnapshot(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.snapshots == nil {
		return
	}
	if old, ok := l.snapshots.get(key); ok {
		l.snapshotBytes -= old.Weight
		l.snapshots.delete(key)
	}
}

// commitSnapshot replaces the snapshot for key after a read that changed no
// revision.
func (l *Local) commitSnapshot(key string, snap *paneSnapshot) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.putSnapshotLocked(key, snap)
}

// commitRead publishes the revision and snapshot together so a list read never
// sees a new revision with an old snapshot (or vice versa).
func (l *Local) commitRead(revisionKey string, rev agytranscript.AgyRevision, snapKey string, snap *paneSnapshot) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.revisions == nil {
		l.revisions = newLocalCache[string, agytranscript.AgyRevision](revisionMax)
	}
	l.revisions.put(revisionKey, rev)
	l.putSnapshotLocked(snapKey, snap)
}

// putSnapshotLocked charges snap's decoded weight and evicts the oldest entries
// against the count and byte budget. An entry more than twice the budget is
// rejected after the previous value is dropped.
func (l *Local) putSnapshotLocked(key string, snap *paneSnapshot) {
	if l.snapshots == nil {
		l.snapshots = newLocalCache[string, *paneSnapshot](agytranscript.SnapshotsKept)
	}
	if old, ok := l.snapshots.get(key); ok {
		l.snapshotBytes -= old.Weight
		l.snapshots.delete(key)
	}
	if snap.Weight > 2*agytranscript.SnapshotBudget {
		return
	}
	for l.snapshots.len() > 0 && (l.snapshots.len() == agytranscript.SnapshotsKept || l.snapshotBytes+snap.Weight > agytranscript.SnapshotBudget) {
		old := l.snapshots.removeOldest()
		l.snapshotBytes -= old.Weight
	}
	l.snapshotBytes += snap.Weight
	l.snapshots.put(key, snap)
}

// metaGet returns and touches the metadata entry for key.
func (l *Local) metaGet(key string) (*metaEntry, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.metas == nil {
		return nil, false
	}
	return l.metas.get(key)
}

// metaPeek returns the metadata entry without changing recency.
func (l *Local) metaPeek(key string) (*metaEntry, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.metas == nil {
		return nil, false
	}
	return l.metas.peek(key)
}

// metaPut stores a metadata entry.
func (l *Local) metaPut(key string, value *metaEntry) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.metas == nil {
		l.metas = newLocalCache[string, *metaEntry](MetaCacheMax)
	}
	l.metas.put(key, value)
}

// metaDelete removes a metadata entry.
func (l *Local) metaDelete(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.metas == nil {
		return
	}
	l.metas.delete(key)
}

// metaFoldCache returns the per-key metadata fold cache, creating it once.
func (l *Local) metaFoldCache() *agytranscript.MetaFoldCache {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.metaFolds == nil {
		l.metaFolds = agytranscript.NewMetaFoldCache(agytranscript.MetaFoldCacheMaxEntries, agytranscript.MetaFoldCacheMaxBytes)
	}
	return l.metaFolds
}

// ScreenErrors returns the owner of conversation-screen error records.
func (l *Local) ScreenErrors() *ScreenErrorBook {
	return &l.screenErrs
}
