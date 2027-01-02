package codexdaemon

import (
	"github.com/nwverse/persona/server/internal/proto"
)

// Serves says the connection was made for spec.
func (c *Remote) Serves(spec proto.CodexServer) bool { return c.spec == spec }

// PendingUpdate returns the connection state and outstanding questions in one snapshot.
func (c *Remote) PendingUpdate() (bool, []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	threads := make([]string, 0, len(c.asks))
	for _, ask := range c.asks {
		threads = append(threads, ask.thread)
	}
	return c.ready, threads
}
