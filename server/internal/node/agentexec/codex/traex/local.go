package traex

// Local is one node's private TRAE live-session set from the previous session-list pass. The node root collects the
// host pane snapshot and settles the ended-turn diff against it through Ended; the owner only knows the TRAE family
// and keeps the map, so the root holds no TRAE live state and takes no lock of its own for it.

import (
	"sync"

	"github.com/nwverse/persona/server/internal/host"
)

// Local tracks the TRAE session ids live on the previous list pass. A zero value is ready to use.
type Local struct {
	mu   sync.Mutex
	live map[string]bool
}

// Ended settles the diff against the current agent snapshot: it returns the TRAE ids that were live last pass but are
// absent from current (their history is refreshed outside the list lock) and replaces the live set with the TRAE rows
// in current. The method only takes the owner's short lock and never calls back into the node.
func (l *Local) Ended(current map[string]host.Agent) []string {
	live := make(map[string]bool, len(current))
	for id, a := range current {
		if a.Agent == agent {
			live[id] = true
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var ended []string
	for id := range l.live {
		if !live[id] {
			ended = append(ended, id)
		}
	}
	l.live = live
	return ended
}
