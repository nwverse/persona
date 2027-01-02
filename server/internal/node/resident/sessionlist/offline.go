package sessionlist

import (
	"sync"
	"time"

	claudedesktop "github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
)

type scanCache struct {
	sync.Mutex
	scan    sessionexec.OfflineScanGate
	gen     uint64
	at      time.Time
	scanDur time.Duration // wall cost of the last full refresh, drives offlineRefreshTTL
	home    string        // whose scan it is: another node's (tests run many in one process) scans its own
	list    []proto.Session
	// desktop: what the desktop app's index said of the list, read with the scan and replaced whole.
	desktop claudedesktop.Listing
}

// AppendOffline appends to dst the recent transcripts without a live agent, straight into the caller's list (sessionList's);
// the directory scan is cached, with a refresh interval that grows with the scan's own cost (see offlineRefreshTTL).
func (n Offline) AppendOffline(dst []proto.Session, live map[string]bool) []proto.Session {
	list := sessionexec.GetOfflineScan(&offlineCache.scan, n.key, time.Now,
		func(k string, now time.Time) sessionexec.OfflineCacheSnapshot[proto.Session] {
			offlineCache.Lock()
			defer offlineCache.Unlock()
			return sessionexec.CheckOfflineCache(offlineCache.at, offlineCache.scanDur, offlineCache.home, offlineCache.list, offlineCache.gen, k, now)
		},
		func(k string, startGen uint64, res sessionexec.OfflineCacheResult[proto.Session, claudedesktop.Listing], now time.Time) {
			offlineCache.Lock()
			defer offlineCache.Unlock()
			sessionexec.CommitOfflineScan(&offlineCache.at, &offlineCache.scanDur, &offlineCache.home, &offlineCache.list, &offlineCache.desktop, offlineCache.gen, k, startGen, res, now)
		},
		func() ([]proto.Session, claudedesktop.Listing) {
			return n.scan(), claudedesktop.ReadIndex(n.home).Listing()
		})
	for i := range list {
		if !live[list[i].SessionID] {
			dst = append(dst, list[i])
		}
	}
	return dst
}

// Desktop is what the last offline scan of this node's home read of the desktop app's index; nothing when another
// home's scan is cached.
func (n Offline) Desktop() claudedesktop.Listing {
	offlineCache.Lock()
	defer offlineCache.Unlock()
	if offlineCache.home != n.key {
		return claudedesktop.Listing{}
	}
	return offlineCache.desktop
}

// ForgetOfflineScan drops the cached scan of offline transcripts: the next list scans again.
func ForgetOfflineScan() {
	offlineCache.Lock()
	offlineCache.gen++
	offlineCache.at = time.Time{}
	offlineCache.Unlock()
}

var offlineCache scanCache

// Offline binds a single scan to the scope for which it is valid.
type Offline struct {
	home, key string
	scan      func() []proto.Session
}

func NewOffline(home, key string, scan func() []proto.Session) Offline {
	return Offline{home, key, scan}
}

// CachedScan gives readers the lock shared with the scan commit. Hold it
// while inspecting the timestamp and rows together.
func CachedScan() *scanCache               { return &offlineCache }
func (c *scanCache) Rows() []proto.Session { return c.list }
func (c *scanCache) Stamp() time.Time      { return c.at }
func (c *scanCache) Restamp(at time.Time)  { c.at = at }
func (c *scanCache) Replace(at time.Time, key string, list []proto.Session) {
	c.at, c.home, c.list = at, key, list
}

// ClearOfflineRows drops the row snapshot without changing the scan scope.
func ClearOfflineRows() {
	offlineCache.Lock()
	offlineCache.at, offlineCache.list = time.Time{}, nil
	offlineCache.Unlock()
}
