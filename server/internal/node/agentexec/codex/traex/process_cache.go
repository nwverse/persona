package traex

// processCache is the process-level TRAE cache shared by every Node generation: a pid's pane (read once from its
// environment; a pid never moves) and a pane's screen status (read at most every statusTTL). It has no host of its
// own: the node resolves a pid's pane only while a host exists and only then publishes it here. Switching the terminal
// engine invalidates both maps.

import (
	"sync"
	"time"
)

const statusTTL = 2 * time.Second

type statusStamp struct {
	status string
	at     time.Time
}

type processCache struct {
	mu     sync.Mutex
	panes  map[int]string
	status map[string]statusStamp
}

var processCacheState = &processCache{
	panes:  map[int]string{},
	status: map[string]statusStamp{},
}

// CachedPane returns the pane a pid was last resolved to.
func CachedPane(pid int) (string, bool) {
	processCacheState.mu.Lock()
	defer processCacheState.mu.Unlock()
	p, ok := processCacheState.panes[pid]
	return p, ok
}

// RememberPane publishes a pid's resolved pane.
func RememberPane(pid int, pane string) {
	processCacheState.mu.Lock()
	defer processCacheState.mu.Unlock()
	processCacheState.panes[pid] = pane
}

// Status returns the last cached status for a pane and reports whether it is still fresh within statusTTL. When the
// entry is absent status is empty; a caller whose read fails keeps a stale one.
func Status(pane string, now time.Time) (status string, fresh bool) {
	processCacheState.mu.Lock()
	defer processCacheState.mu.Unlock()
	st, ok := processCacheState.status[pane]
	if !ok {
		return "", false
	}
	return st.status, now.Sub(st.at) < statusTTL
}

// RememberStatus publishes a pane's screen status at now.
func RememberStatus(pane, status string, now time.Time) {
	processCacheState.mu.Lock()
	defer processCacheState.mu.Unlock()
	processCacheState.status[pane] = statusStamp{status: status, at: now}
}

// ResetProcessCache drops every cached pid pane and pane status; the terminal engine switch calls it so a new engine's
// host panes and screens are not inherited from the old one.
func ResetProcessCache() {
	processCacheState.mu.Lock()
	processCacheState.panes = map[int]string{}
	processCacheState.status = map[string]statusStamp{}
	processCacheState.mu.Unlock()
}
