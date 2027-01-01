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
