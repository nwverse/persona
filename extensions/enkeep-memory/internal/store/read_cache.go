package store

import (
	"container/list"
	"fmt"
	"sync"
	"sync/atomic"
)

// Unified bounded read-through cache for sidecar-derived values.
//
// Four read domains share one byte budget: member summaries, externalized
// evidence rows, cold-entry field projections, and quoted text. Keys carry the
// sidecar generation so entries from a compacted generation can be dropped
// atomically and never count against the new generation's budget.
//
// The accounting unit is the decoded value size plus the id/key bytes and a
// fixed per-entry overhead that covers map nodes, list nodes, and key strings.
// The hard cap is strict: an insertion that would exceed the cap evicts least
// recently used entries until the charged bytes are at or below the cap. An
// entry larger than the whole cap is never retained.
const (
	// ServeReadCacheMaxBytes is the shared hard cap for every read domain.
	ServeReadCacheMaxBytes int64 = 12 * 1024 * 1024 // 12 MiB, decimal budget fixed by design
	// readCacheEntryOverhead covers per-entry map/list node and bookkeeping bytes.
	readCacheEntryOverhead int64 = 64
)

// ReadCacheDomain identifies a value family sharing the unified budget.
type ReadCacheDomain string

const (
	ReadCacheMemberSummary ReadCacheDomain = "member_summary"
	ReadCacheEvidence      ReadCacheDomain = "evidence"
	ReadCacheColdFields    ReadCacheDomain = "cold_fields"
	ReadCacheQuotes        ReadCacheDomain = "quotes"
)

// ReadCacheStats is the exported byte/entry/eviction accounting snapshot.
// Metric names for the runtime log/exporter are serve_readcache_bytes,
// serve_readcache_entries, serve_readcache_evictions, serve_readcache_hits,
// and serve_readcache_misses (per domain labels).
type ReadCacheStats struct {
	Bytes     int64
	Entries   int64
	Hits      int64
	Misses    int64
	Evictions int64
}

type readCacheItem struct {
	key    string
	domain ReadCacheDomain
	gen    int
	id     string
	value  any
	bytes  int64
}

// serveReadCache is a concurrency-safe byte-billed LRU. It performs no disk or
// sidecar I/O under its own lock; callers fetch values outside the lock and
// insert them afterwards.
type serveReadCache struct {
	mu       sync.Mutex
	maxBytes int64
	ll       *list.List // front = most recently used
	items    map[string]*list.Element
	bytes    int64
	hits     atomic.Int64
	misses   atomic.Int64
	evicted  atomic.Int64
}

func newServeReadCache() *serveReadCache {
	return &serveReadCache{
		maxBytes: ServeReadCacheMaxBytes,
		ll:       list.New(),
		items:    make(map[string]*list.Element),
	}
}

// readCacheKey builds the composite key. Generation is part of the key so a
// stale generation never collides with a freshly compacted one.
func readCacheKey(domain ReadCacheDomain, gen int, id string) string {
	return string(domain) + "\x00" + itoa(gen) + "\x00" + id
}

func itoa(n int) string {
	// Small local integer formatter avoiding an extra import in this hot path.
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// estimateReadCacheBytes charges the decoded representation length, the id and
// domain key, and fixed bookkeeping overhead. fmt rendering covers every cached
// value shape (including structs with unexported fields) without reflection
// tables and is conservative enough to bound Go object overhead.
func estimateReadCacheBytes(domain ReadCacheDomain, gen int, id string, value any) int64 {
	n := int64(len(id)) + int64(len(domain)) + int64(len(itoa(gen))) + readCacheEntryOverhead
	if value != nil {
		n += int64(len(fmt.Sprintf("%#v", value)))
	}
	if n < readCacheEntryOverhead {
		n = readCacheEntryOverhead
	}
	return n
}

// get returns a cached value and marks it recently used. A generation mismatch
// is treated as a miss and removes the stale entry.
func (c *serveReadCache) get(domain ReadCacheDomain, gen int, id string) (any, bool) {
	if c == nil || id == "" {
		return nil, false
	}
	key := readCacheKey(domain, gen, id)
	c.mu.Lock()
	el := c.items[key]
	if el == nil {
		c.mu.Unlock()
		c.misses.Add(1)
		return nil, false
	}
	item := el.Value.(*readCacheItem)
	if item.gen != gen {
		c.removeLocked(el)
		c.mu.Unlock()
		c.misses.Add(1)
		return nil, false
	}
	c.ll.MoveToFront(el)
	v := item.value
	c.mu.Unlock()
	c.hits.Add(1)
	return v, true
}

// put inserts or replaces one value, then evicts least-recently-used entries
// until the total charged bytes are at or below the hard cap.
func (c *serveReadCache) put(domain ReadCacheDomain, gen int, id string, value any) {
	if c == nil || id == "" || value == nil {
		return
	}
	charged := estimateReadCacheBytes(domain, gen, id, value)
	if charged > c.maxBytes {
		// A single value larger than the whole budget must not pin the cache;
		// the read-through caller still returns the freshly fetched value.
		return
	}
	key := readCacheKey(domain, gen, id)
	c.mu.Lock()
	if el := c.items[key]; el != nil {
		old := el.Value.(*readCacheItem)
		c.bytes -= old.bytes
		old.value = value
		old.bytes = charged
		old.gen = gen
		c.bytes += charged
		c.ll.MoveToFront(el)
	} else {
		item := &readCacheItem{key: key, domain: domain, gen: gen, id: id, value: value, bytes: charged}
		el := c.ll.PushFront(item)
		c.items[key] = el
		c.bytes += charged
	}
	for c.bytes > c.maxBytes && c.ll.Len() > 0 {
		oldest := c.ll.Back()
		if oldest == nil {
			break
		}
		c.removeLocked(oldest)
		c.evicted.Add(1)
	}
	c.mu.Unlock()
}

// removeLocked deletes an element and its charged bytes. Caller holds c.mu.
func (c *serveReadCache) removeLocked(el *list.Element) {
	item := el.Value.(*readCacheItem)
	c.ll.Remove(el)
	delete(c.items, item.key)
	c.bytes -= item.bytes
	if c.bytes < 0 {
		c.bytes = 0
	}
}

// resetDomain drops every entry of one sidecar domain, typically when its
// generation is compacted and the on-disk file/offset index is replaced.
func (c *serveReadCache) resetDomain(domain ReadCacheDomain) int64 {
	if c == nil {
		return 0
	}
	var dropped int64
	c.mu.Lock()
	for el := c.ll.Back(); el != nil; {
		prev := el.Prev()
		item := el.Value.(*readCacheItem)
		if item.domain == domain {
			dropped += item.bytes
			c.removeLocked(el)
		}
		el = prev
	}
	c.mu.Unlock()
	return dropped
}

// trimToBytes evicts oldest entries until charged bytes are at most target.
// Used by memory-pressure handling; target <= 0 clears the cache.
func (c *serveReadCache) trimToBytes(target int64) {
	if c == nil {
		return
	}
	c.mu.Lock()
	for c.bytes > target && c.ll.Len() > 0 {
		oldest := c.ll.Back()
		if oldest == nil {
			break
		}
		c.removeLocked(oldest)
		c.evicted.Add(1)
	}
	c.mu.Unlock()
}

// ShrinkForPressure halves the resident byte budget occupancy, giving the
// runtime room before an explicit reclaim cycle.
func (c *serveReadCache) ShrinkForPressure() {
	if c == nil {
		return
	}
	c.mu.Lock()
	target := c.bytes / 2
	c.mu.Unlock()
	c.trimToBytes(target)
}

// Stats returns an immutable snapshot of accounting counters.
func (c *serveReadCache) Stats() ReadCacheStats {
	if c == nil {
		return ReadCacheStats{}
	}
	c.mu.Lock()
	bytes := c.bytes
	entries := len(c.items)
	c.mu.Unlock()
	return ReadCacheStats{
		Bytes:     bytes,
		Entries:   int64(entries),
		Hits:      c.hits.Load(),
		Misses:    c.misses.Load(),
		Evictions: c.evicted.Load(),
	}
}

// ServeReadCacheStats reports the shared read cache counters for the state.
// A nil cache reports zeros; callers never need to allocate one just to observe.
func (s *State) ServeReadCacheStats() ReadCacheStats {
	if s == nil || s.readCache == nil {
		return ReadCacheStats{}
	}
	return s.readCache.Stats()
}

// ensureReadCache returns the shared hub, allocating one for states built
// directly by tests or older load paths that did not run init.
func (s *State) ensureReadCache() *serveReadCache {
	if s == nil {
		return nil
	}
	if s.readCache == nil {
		s.readCache = newServeReadCache()
		// Wire once at allocation; later projections share the pointer and
		// must not rewrite sidecar fields while readers may be active.
		s.wireReadCacheToSidecars()
	}
	return s.readCache
}

// wireReadCacheToSidecars attaches the shared byte budget to every sidecar
// reachable from this state. Attachments are pointer assignments only and are
// safe after open; generation resets through the attached hub.
func (s *State) wireReadCacheToSidecars() {
	if s == nil || s.readCache == nil {
		return
	}
	if s.evSidecar != nil {
		s.evSidecar.readCache = s.readCache
	}
	if s.hotSidecar != nil {
		s.hotSidecar.readCache = s.readCache
	}
	if s.msSidecar != nil {
		s.msSidecar.readCache = s.readCache
	}
	if s.quotes != nil {
		s.quotes.attachReadCache(s.readCache)
	}
}

func (s *State) readCacheGet(domain ReadCacheDomain, gen int, id string) (any, bool) {
	if s == nil || s.readCache == nil {
		return nil, false
	}
	return s.readCache.get(domain, gen, id)
}

func (s *State) readCachePut(domain ReadCacheDomain, gen int, id string, value any) {
	if s == nil || s.readCache == nil || value == nil {
		return
	}
	s.readCache.put(domain, gen, id, value)
}

// readCacheResetDomain drops one domain's entries (generation replacement).
func (s *State) readCacheResetDomain(domain ReadCacheDomain) {
	if s == nil || s.readCache == nil {
		return
	}
	s.readCache.resetDomain(domain)
}
