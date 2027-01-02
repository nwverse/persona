package codexdaemon

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/proto"
)

// Blocked Codex home directories (#24650): parallel to claudedirs.go's blocked Claude Code config directories.
// Matching CODEX_HOME directories are excluded from process discovery, codex_inventory persistence, hooks.json
// installation, SQLite/rollout indexing, remote attachment and session listing. The node's own default home
// (~/.codex / LegacyHome) is never blocked.

// SetBlockedDirs applies the hub's blocked Codex directory patterns (node.configure codex_dirs_blocked),
// immediately pruning blocked homes, servers, threads, remotes and cached rows so no further hooks or SQLite scans
// touch them.
func (n *Registry) SetBlockedDirs(patterns []string) {
	r := n
	if r == nil {
		return
	}
	patterns = proto.CleanCodexDirPatterns(patterns)

	var prunedHomes []string
	var closedRemotes []*Remote
	r.mu.Lock()
	before := r.blockedDirs
	changed := !slices.Equal(before, patterns)
	r.blockedDirs = patterns
	def := canonicalCodexHome(n.defaultHome(), n.home)
	legacy := r.config.LegacyHome
	isBlocked := func(home string) bool {
		return codexhome.BlockedCanonical(n.home, home, canonicalCodexHome(home, n.home), def, legacy, patterns, func(raw string) string {
			return canonicalCodexHome(raw, n.home)
		})
	}
	prunedHomes, closedRemotes = n.removeHomesLocked(isBlocked)
	r.mu.Unlock()
	n.finishCodexHomeRemoval(prunedHomes, closedRemotes, changed || len(prunedHomes) > 0 || len(closedRemotes) > 0, changed || len(prunedHomes) > 0 || len(closedRemotes) > 0)
}

// finishCodexHomeRemoval closes detached remotes and drops caches whose locks must not be taken under r.mu.
func (n *Registry) finishCodexHomeRemoval(homes []string, closed []*Remote, notify, remember bool) {
	r := n
	for _, c := range closed {
		c.close()
	}
	if len(homes) > 0 {
		if n.native != nil {
			n.native.Delete(homes...)
		}
		r.Index().Forget(homes)
		r.noteExternalHomes(homes)
		r.pruneGonePrunedHomes(time.Now())
	}
	if !notify {
		return
	}
	if remember {
		n.Remember()
	}
	n.updates.Soon()
	select {
	case r.reconnect <- struct{}{}:
	default:
	}
}

// Directories returns every Codex home directory the node knows of (default, active/remembered homes, and
// running processes seen even while blocked), with blocked homes marked and never scanned.
func (n *Registry) Directories() []proto.CodexDir {
	r := n
	if r == nil {
		return []proto.CodexDir{}
	}
	r.mu.Lock()
	legacy := r.config.LegacyHome
	patterns := slices.Clone(r.blockedDirs)
	homes := slices.Clone(r.config.Homes)
	found := slices.Clone(r.foundHomes)
	running := make(map[string]int, len(r.liveHomeProcs))
	for h, cnt := range r.liveHomeProcs {
		running[h] = cnt
	}
	threadCounts := map[string]int{}
	for _, src := range r.threads {
		if src.home != "" {
			threadCounts[src.home]++
		}
	}
	r.mu.Unlock()

	def := canonicalCodexHome(n.defaultHome(), n.home)
	canonicalize := func(raw string) string { return canonicalCodexHome(raw, n.home) }
	return codexhome.ListDirs(n.home, def, legacy, patterns, homes, found, running, threadCounts, canonicalize)
}
