package logicalhistory

import (
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	projectionCacheCompleteTTL   = time.Second
	projectionCacheIncompleteTTL = 250 * time.Millisecond
	projectionCacheMaxEntries    = 64
)

type projectionCacheKey struct {
	machine   string
	fleetVer  uint64
	indexVer  uint64
	recentVer uint64
}

type projectionCacheEntry struct {
	list           []proto.Session
	known          bool
	complete       bool
	sourceListed   bool
	sourceComplete bool
	segments       map[string]*byte
	hasSegments    bool
	expiresAt      time.Time
}

// projectionCache coalesces repeated logicalDevices.projectSessions calls that
// observe the exact same (machine, fleetVer, indexVer, recentVer) snapshot.
type projectionCache struct {
	mu            sync.Mutex
	lastFleetVer  uint64
	lastIndexVer  uint64
	lastRecentVer uint64
	entries       map[projectionCacheKey]projectionCacheEntry
}

func (c *projectionCache) get(key projectionCacheKey, needSegments bool, now time.Time) (projectionCacheEntry, bool) {
	if c == nil || key.fleetVer == 0 || key.indexVer == 0 {
		return projectionCacheEntry{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || !now.Before(e.expiresAt) || (needSegments && !e.hasSegments) {
		return projectionCacheEntry{}, false
	}
	return e, true
}

func (c *projectionCache) put(key projectionCacheKey, entry projectionCacheEntry) {
	if c == nil || key.fleetVer == 0 || key.indexVer == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[projectionCacheKey]projectionCacheEntry, 8)
	}
	if c.lastFleetVer != key.fleetVer || c.lastIndexVer != key.indexVer || c.lastRecentVer != key.recentVer || len(c.entries) >= projectionCacheMaxEntries {
		clear(c.entries)
		c.lastFleetVer = key.fleetVer
		c.lastIndexVer = key.indexVer
		c.lastRecentVer = key.recentVer
	}
	entry.list = slices.Clone(entry.list)
	if entry.segments != nil {
		entry.segments = maps.Clone(entry.segments)
	}
	c.entries[key] = entry
}

func (c *projectionCache) Invalidate() {
	if c == nil {
		return
	}
	c.mu.Lock()
	clear(c.entries)
	c.mu.Unlock()
}
