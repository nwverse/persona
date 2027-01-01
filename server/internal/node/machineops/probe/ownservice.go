package probe

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// OwnServiceCache shares a harness's last answer between launcher checks and
// explicit own-service requests. Its zero value is ready for use.
type OwnServiceCache struct {
	mu      sync.Mutex
	entries map[string]*ownServiceEntry
}

type ownServiceEntry struct {
	state proto.OwnServiceState
	at    time.Time
}

// Lookup refreshes an expired answer without holding the lock during discovery.
func (c *OwnServiceCache) Lookup(ctx context.Context, key, agent string, find func(context.Context, string) proto.OwnServiceState) proto.OwnServiceState {
	c.mu.Lock()
	seen := c.entries[key]
	c.mu.Unlock()

	previous := proto.OwnServiceState{Agent: agent}
	if seen != nil {
		previous = seen.state
		ttl := 10 * time.Minute
		if !previous.Known {
			ttl = time.Minute
		}
		if time.Since(seen.at) < ttl {
			return previous
		}
	}
	if ctx.Err() != nil {
		return previous
	}
	state := find(ctx, agent)
	c.mu.Lock()
	defer c.mu.Unlock()
	// Each publication installs a new immutable entry. A slower probe must
	// neither replace a concurrent answer nor restart its clock.
	if current := c.entries[key]; current != seen {
		return current.state
	}
	if ctx.Err() != nil {
		return previous
	}
	if c.entries == nil {
		c.entries = make(map[string]*ownServiceEntry)
	}
	c.entries[key] = &ownServiceEntry{state: state, at: time.Now()}
	return state
}
