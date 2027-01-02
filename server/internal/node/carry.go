package node

import (
	"maps"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/reclaim"
	"github.com/nwverse/persona/server/internal/node/resident/ownerlines"
	"github.com/nwverse/persona/server/internal/node/secgate/readonlyreport"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/node/transcriptindex/metadata"
)

// A resident node (attach.go) makes a new Node for every hub connection. Carrying background-task scans and quick
// metas across reconnects avoids re-reading gigabytes of unchanged transcripts on every hub slot switch. Each carried
// scan is revalidated on first use (os.SameFile + hashed head); carried quick metas clear readAt so changed files are
// never skipped by metaMinInterval and only size+mtime matches reuse cached head+tail metadata.

// finishedCarry preserves a resident node's in-memory finished-terminal grace clocks and ownership fallbacks across
// hub reconnects (attach.go) so a transient reconnect never resets a 30-minute idle reclaim timer to zero. A full
// node process restart still starts fresh in memory. blockedAt is the same kind of continuous clock (agent_status.go).
type finishedCarry struct {
	mu        sync.Mutex
	terminals reclaim.Book
	blockedAt map[string]time.Time
	state     record.PendingCarry // the newest connection's, for the limits pending in it
}

// connectionCarry bundles the resident cross-connection carriers; unread is the per-replacement one-shot DTO.
type connectionCarry struct {
	bg         *transcriptindex.Carry[metadata.Meta, *metadata.Scan]
	finished   *finishedCarry
	unread     *unreadCarry
	ownerLines *ownerlines.Report
	readonly   *readonlyreport.Registry
}

func (c *connectionCarry) adopt(n *Node) {
	n.metadata().Adopt(c.bg)
	n.adoptFinishedTerminals(c.finished)
	n.unread = c.unread
	n.ownerLines.Adopt(c.ownerLines)
	n.state.AdoptPending(&c.finished.state)
	if c.readonly != nil {
		n.reportGrants.Set(c.readonly)
	}
}

func (c *connectionCarry) handOver(n *Node) {
	n.metadata().HandOver(c.bg)
	n.handOverFinishedTerminals(c.finished)
}

// mergeCarryMap copies src into dst for keys dst does not already hold, returning dst (initialized when needed).
func mergeCarryMap[K comparable, V any](dst map[K]V, src map[K]V) map[K]V {
	for k, v := range src {
		if _, ok := dst[k]; !ok {
			if dst == nil {
				dst = map[K]V{}
			}
			dst[k] = v
		}
	}
	return dst
}

// adoptFinishedTerminals restores the finished-terminal grace clocks and ownership records handed over by the previous
// connection's Node. Called before Serve while nothing else runs on n.
func (n *Node) adoptFinishedTerminals(c *finishedCarry) {
	if c == nil {
		return
	}
	c.mu.Lock()
	terminals, blocked := c.terminals, c.blockedAt
	c.terminals, c.blockedAt = reclaim.Book{}, nil
	c.mu.Unlock()
	n.mu.Lock()
	defer n.mu.Unlock()
	n.terminals.Adopt(terminals)
	n.blockedAt = mergeCarryMap(n.blockedAt, blocked)
}

// handOverFinishedTerminals saves n's finished-terminal grace clocks and ownership records for the next connection's
// Node once Serve returns.
func (n *Node) handOverFinishedTerminals(c *finishedCarry) {
	if c == nil {
		return
	}
	n.mu.Lock()
	terminals := n.terminals.Snapshot()
	blocked := maps.Clone(n.blockedAt)
	n.mu.Unlock()
	c.mu.Lock()
	c.terminals, c.blockedAt = terminals, blocked
	c.mu.Unlock()
}
