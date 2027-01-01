package codexdaemon

import (
	"context"
	"slices"
)

// ArchivePeers checks that every configured owner of this home is connected.
func (r *Registry) ArchivePeers(id string, src Source) (map[string]*Remote, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.handed || r.liveRollouts[id] != "" || r.liveRollouts[src.thread] != "" ||
		r.dirBlockedLocked(src.home) || !slices.Contains(r.config.Homes, src.home) {
		return nil, false
	}
	peers := map[string]*Remote{}
	for _, spec := range r.config.Servers {
		if spec.Home == src.home && (r.remotes[spec.ID] == nil || r.remotes[spec.ID].Spec() != spec) {
			return nil, false
		}
	}
	for key, c := range r.remotes {
		if c.spec.Home == src.home {
			peers[key] = c
		}
	}
	return peers, true
}

// ArchiveReader refuses to probe an owner that already tracks this thread.
func (c *Remote) ArchiveReader(thread string) func(context.Context, string, any, any) error {
	c.mu.Lock()
	wire, ready := c.wire, c.ready
	_, tracked := c.threads[thread]
	c.mu.Unlock()
	if !ready || wire == nil || tracked || c.HasThreadAsk(thread) {
		return nil
	}
	return wire.Call
}
