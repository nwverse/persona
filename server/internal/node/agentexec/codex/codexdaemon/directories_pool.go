package codexdaemon

import (
	"slices"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Registry) dirBlockedLocked(home string) bool {
	if n == nil {
		return false
	}
	return n.codexDirBlockedWith(home, n.config.LegacyHome, n.blockedDirs, nil)
}

func (n *Registry) codexDirBlockedWith(home, legacy string, patterns []string, pass func(string) string) bool {
	if len(patterns) == 0 {
		return false
	}
	def := canonicalIn(n.defaultHome(), n.home, pass)
	canon := canonicalIn(home, n.home, pass)
	return codexhome.BlockedCanonical(n.home, home, canon, def, legacy, patterns, func(raw string) string {
		return canonicalIn(raw, n.home, pass)
	})
}

// The default home's canonical path is shared with the pass's other path lookups. The blocklist and legacy home
// are still read from the registry so a configuration update is visible during a rebuild.
func (n *Registry) DirBlocked(home string, pass func(string) string) bool {
	if n == nil {
		return false
	}
	n.mu.Lock()
	legacy, patterns := n.config.LegacyHome, slices.Clone(n.blockedDirs)
	n.mu.Unlock()
	return n.codexDirBlockedWith(home, legacy, patterns, pass)
}

// removeCodexHomesLocked detaches every registry, session and connection state for homes selected by shouldRemove.
// The caller holds r.mu and must call finishCodexHomeRemoval after unlocking to close connections and index scans.
func (n *Registry) removeHomesLocked(shouldRemove func(string) bool) ([]string, []*Remote) {
	r := n
	var homes []string
	var closed []*Remote
	serverIDs := map[string]bool{}
	r.config.Homes = slices.DeleteFunc(r.config.Homes, func(h string) bool {
		if !shouldRemove(h) {
			return false
		}
		homes = append(homes, h)
		return true
	})
	r.config.Servers = slices.DeleteFunc(r.config.Servers, func(s proto.CodexServer) bool {
		if !shouldRemove(s.Home) {
			return false
		}
		serverIDs[s.ID] = true
		delete(r.remoteDiags, s.Endpoint)
		homes = append(homes, s.Home)
		return true
	})
	for id := range serverIDs {
		r.retryBook.Forget(id)
		delete(r.config.Joined, id)
	}
	if r.exits != nil {
		r.exits.Prune(shouldRemove, serverIDs)
	}
	for sid, inst := range r.config.Joined {
		if serverIDs[inst] {
			delete(r.config.Joined, sid)
		}
	}
	for id, src := range r.threads {
		if !shouldRemove(src.home) {
			continue
		}
		homes = append(homes, src.home)
		delete(r.threads, id)
		delete(r.lastRows, id)
		delete(r.lastPaneRows, id)
		delete(r.liveRollouts, id)
		delete(r.liveEndpoints, id)
		delete(r.liveCanQuit, id)
		delete(r.desktopAsks, id)
		delete(r.unknownDesktopAsks, id)
		delete(r.config.Joined, id)
	}
	codexhome.DropHomeKeys(r.listedHomes, shouldRemove)
	codexhome.DropHomeKeys(r.appThreadsGen, shouldRemove)
	codexhome.DropHomeKeys(r.rolloutSnaps, shouldRemove)
	codexhome.DropHomeKeys(r.stdioHomes, shouldRemove)
	codexhome.DropHomeKeys(r.desktopHomes, shouldRemove)
	codexhome.DropHomeKeys(r.daemonRestarts, shouldRemove)
	for pane, home := range r.byPane {
		if shouldRemove(home) {
			delete(r.byPane, pane)
			delete(r.byPanePID, pane)
			delete(r.byPanePIDStart, pane)
		}
	}
	for id, c := range r.remotes {
		if c == nil || !shouldRemove(c.spec.Home) {
			continue
		}
		homes = append(homes, c.spec.Home)
		closed = append(closed, c)
		c.queues.Retire()
		delete(r.remotes, id)
		r.retryBook.Forget(id)
		delete(r.remoteDiags, c.spec.Endpoint)
	}
	return homes, closed
}
