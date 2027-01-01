package kb

import (
	"context"
	"time"
)

// indexContext runs only after the disk claim has ended. The local files remain
// authoritative if a canceled or disconnected index mirror cannot be updated.
func (e *Engine) indexContext(ctx context.Context, kind, id, name string, t Tagging, one string, updated time.Time) {
	if e.IndexContext != nil {
		e.IndexContext(ctx, kind, id, name, t, one, updated)
	} else {
		e.index(kind, id, name, t, one, updated)
	}
}

// queueIndex captures the committed snapshot; publication runs after mutation locks.
// A nil queue preserves the synchronous helper contract outside compression.
func (e *Engine) queueIndex(queue *[]func(), ctx context.Context, kind, id, name string, tags Tagging, one string, updated time.Time) {
	publish := func() { e.indexContext(ctx, kind, id, name, tags, one, updated) }
	if queue == nil {
		publish()
	} else {
		*queue = append(*queue, publish)
	}
}
