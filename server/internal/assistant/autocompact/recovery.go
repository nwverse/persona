package autocompact

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
)

// Cache prewarms source records only. Checkpoints, live receipts and
// authorization always come from the requesting conversation.
type Cache struct {
	mu      sync.Mutex
	entries map[[2]string]cached
	busy    map[[2]string]bool
}
type cached struct {
	data  prompts.CompactRecovery
	at    time.Time
	epoch int64
}

func (c *Cache) Prepare(ctx context.Context, key [2]string, epoch int64, read func(context.Context) prompts.CompactRecovery) {
	c.mu.Lock()
	if c.busy[key] {
		c.mu.Unlock()
		return
	}
	if c.busy == nil {
		c.busy = map[[2]string]bool{}
	}
	c.busy[key] = true
	c.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		data := read(ctx)
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.busy, key)
		// A scoped wait lookup has a shorter deadline than the enclosing prewarm.
		if ctx.Err() != nil || strings.Contains(data.Unknown, "timeout") {
			if c.entries[key].epoch == epoch {
				delete(c.entries, key)
			}
			return
		}
		c.save(key, epoch, data)
	}()
}
func (c *Cache) save(key [2]string, epoch int64, data prompts.CompactRecovery) {
	if c.entries == nil || len(c.entries) >= 512 {
		c.entries = map[[2]string]cached{}
	}
	c.entries[key] = cached{data, time.Now(), epoch}
}
func (c *Cache) Load(key [2]string, epoch int64) (prompts.CompactRecovery, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok || entry.epoch != epoch || time.Since(entry.at) >= 2*time.Minute {
		return prompts.CompactRecovery{}, false
	}
	return entry.data, true
}
func (c *Cache) Preparing(key [2]string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.busy[key]
}
