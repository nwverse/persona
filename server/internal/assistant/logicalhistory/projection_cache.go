package logicalhistory

import (
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	projectionCacheCompleteTTL   = time.Second
	projectionCacheIncompleteTTL = 250 * time.Millisecond
	projectionCacheMaxEntries    = 64
)

type projectionCacheKey struct {
	machine    string
	machineVer uint64
	indexVer   uint64
	recentVer  uint64
}

type projectionCacheEntry struct {
	key            projectionCacheKey
	list           []proto.Session
	known          bool
	complete       bool
	sourceListed   bool
	sourceComplete bool
	segments       map[string]*byte
	expiresAt      time.Time

	// A root can read live rows and retired subagents on other machines.
	dependencies map[string]uint64
	logical      []db.LogicalConversation
}

// Keep one immutable snapshot per requested machine, including aliases.
type projectionCache struct {
	mu      sync.Mutex
	entries map[string]projectionCacheEntry
}

func (e *projectionCacheEntry) current(devs fleetinventory.SessionListSource) bool {
	for id, version := range e.dependencies {
		if version == 0 || fleetinventory.MachineSessionsVersion(devs, id) != version {
			return false
		}
	}
	return fleetinventory.MachineSessionsVersion(devs, e.key.machine) == e.key.machineVer
}

// A list event can force a strict index reload even when this machine's
// logical inputs are unchanged. Include roots and private segments on every
// alias, in index order, without retaining the fleet's backing array.
func projectionRows(rows []db.LogicalConversation, aliases []string) []db.LogicalConversation {
	var relevant []db.LogicalConversation
	for i := range rows {
		c := &rows[i]
		if slices.Contains(aliases, c.MachineID) || slices.ContainsFunc(c.Segments, func(seg logwire.Segment) bool {
			return slices.Contains(aliases, seg.MachineID)
		}) {
			relevant = append(relevant, *c)
		}
	}
	return relevant
}

func (d *logicalDevices) cachedProjection(key projectionCacheKey, rows []db.LogicalConversation, now time.Time) (projectionCacheEntry, bool) {
	c := &d.s.logical.projCache
	c.mu.Lock()
	e, ok := c.entries[key.machine]
	c.mu.Unlock()
	if !ok || !now.Before(e.expiresAt) || e.key.machineVer != key.machineVer || e.key.recentVer != key.recentVer || !e.current(d.Devices) {
		return projectionCacheEntry{}, false
	}
	if e.key.indexVer != key.indexVer {
		logical := projectionRows(rows, d.s.devices.PhysicalAliases(key.machine))
		if !reflect.DeepEqual(e.logical, logical) {
			return projectionCacheEntry{}, false
		}
		// Compare at most once per reload. Never refresh the TTL or bring
		// back a snapshot that was evicted while comparing the inputs.
		c.mu.Lock()
		if live, ok := c.entries[key.machine]; ok && live.key == e.key && live.expiresAt == e.expiresAt && key.indexVer > e.key.indexVer {
			live.key.indexVer = key.indexVer
			c.entries[key.machine] = live
		}
		c.mu.Unlock()
	}
	return e, true
}

func (c *projectionCache) put(entry projectionCacheEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]projectionCacheEntry, 8)
	}
	id := entry.key.machine
	if prev, ok := c.entries[id]; ok {
		if prev.key.machineVer > entry.key.machineVer || prev.key.indexVer > entry.key.indexVer || prev.key.recentVer > entry.key.recentVer {
			return
		}
	} else if len(c.entries) >= projectionCacheMaxEntries {
		var oldest string
		var expiry time.Time
		for machine, e := range c.entries {
			if expiry.IsZero() || e.expiresAt.Before(expiry) {
				oldest, expiry = machine, e.expiresAt
			}
		}
		delete(c.entries, oldest)
	}
	c.entries[id] = entry
}

func (c *projectionCache) Invalidate() {
	c.mu.Lock()
	clear(c.entries)
	c.mu.Unlock()
}
