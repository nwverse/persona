package mcpdiscovery

import (
	"context"
	"time"
)

const defaultHeartbeat = 30 * time.Second

// ChangeSnapshotter reads the current MCP tool-list revision cursor and a channel closed on the next change.
// *exttools.Changes satisfies this interface directly.
type ChangeSnapshotter interface {
	Snapshot() (cursor string, changed <-chan struct{})
}

// ModuleCapturer pins the effective built-in module snapshot in ctx for the duration of one discovery listing.
// *modruntime.Runtime satisfies this interface directly.
type ModuleCapturer interface {
	Capture(ctx context.Context) context.Context
}

type collaborators struct {
	changes     ChangeSnapshotter
	modules     ModuleCapturer
	heartbeatOf func() time.Duration
	watchEvent  func(string)
}

// Option configures independent construction-time collaborators on a Component.
type Option func(*Component)

// WithCollaborators wires independent Core collaborators and dynamic watch hooks directly onto Component without
// routing them through Host. Any omitted, nil, or non-positive collaborator degrades safely without panicking:
//   - changes: nil returns ("", nil), yielding an empty base cursor and a never-firing watch channel;
//   - modules: nil returns ctx unchanged;
//   - heartbeatOf: nil or returning <= 0 falls back to defaultHeartbeat (30s) so time.NewTimer never busy-loops;
//   - watchEvent: nil is a no-op.
func WithCollaborators(
	changes ChangeSnapshotter,
	modules ModuleCapturer,
	heartbeatOf func() time.Duration,
	watchEvent func(string),
) Option {
	return func(c *Component) {
		c.deps = collaborators{
			changes:     changes,
			modules:     modules,
			heartbeatOf: heartbeatOf,
			watchEvent:  watchEvent,
		}
	}
}

func (c *Component) toolsSnapshot() (string, <-chan struct{}) {
	if c == nil || c.deps.changes == nil {
		return "", nil
	}
	return c.deps.changes.Snapshot()
}

func (c *Component) captureModules(ctx context.Context) context.Context {
	if c == nil || c.deps.modules == nil {
		return ctx
	}
	return c.deps.modules.Capture(ctx)
}

func (c *Component) heartbeat() time.Duration {
	if c != nil && c.deps.heartbeatOf != nil {
		if d := c.deps.heartbeatOf(); d > 0 {
			return d
		}
	}
	return defaultHeartbeat
}

func (c *Component) noteWatchEvent(event string) {
	if c != nil && c.deps.watchEvent != nil {
		c.deps.watchEvent(event)
	}
}
