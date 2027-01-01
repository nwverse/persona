package codexdaemon

import (
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"

	"github.com/nwverse/persona/server/internal/localpath"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/proto"
)

// HomeHasActiveTurn reports whether anything says that a turn still runs in home. A restart is safe only when
// nothing does, so what cannot be read counts as one.
func (n *Registry) HomeHasActiveTurn(home string) bool {
	r := n
	if r == nil {
		return true
	}
	home = canonicalCodexHome(home, n.home)
	var remotes []*Remote
	r.mu.Lock()

	for _, c := range r.remotes {
		if c.spec.Home == home {
			remotes = append(remotes, c)
		}
	}
	r.mu.Unlock()
	verified := false
	for _, c := range remotes {
		active, idle := c.Activity().Classify()
		if active {
			return true
		}
		verified = verified || idle
	}
	if n.activity.CodexHookTurnIn(home) || !verified && n.writerIn(home) {
		return true
	}
	type rollout struct {
		path, thread string
		live         bool
	}
	var indexed []rollout // as they are after the look at the processes
	r.mu.Lock()
	for id, src := range r.threads {
		if src.home == home {
			indexed = append(indexed, rollout{src.path, src.thread, r.liveRollouts[id] != ""})
		}
	}
	r.mu.Unlock()
	for _, src := range indexed {
		path := src.path
		if path == "" {
			path = codexhistory.RolloutPath(home, src.thread)
		}
		if n.codexRolloutActive(path, src.live) {
			return true
		}
	}
	// A CLI that just started may not be in the registry yet.
	recent, readable := n.activity.RecentRollouts(home)
	for _, src := range recent {
		if codexdesktop.PathWithin(src, filepath.Join(home, "sessions")) && n.codexRolloutActive(src, false) {
			return true
		}
	}
	return !readable
}

// codexWriterIn: a process has one of home's rollouts open, or the processes cannot be told.
func (n *Registry) writerIn(home string) bool {
	hostproc.InvalidateProcSnapshot() // discovery may be using an earlier one
	procs, listed := n.Scan()
	writers, read := n.activity.OpenFiles(procs)
	if !listed || !read {
		return true
	}
	for _, paths := range writers {
		for _, path := range paths {
			if codexdesktop.PathWithin(localpath.ResolveExisting(path, filepath.EvalSymlinks), home) {
				return true
			}
		}
	}
	return false
}

// codexRolloutActive: the rollout has an open turn. live: a process holds it, so one that cannot be read has.
func (n *Registry) codexRolloutActive(path string, live bool) bool {
	st, err := os.Stat(path)
	if err != nil {
		return live
	}
	if !live && time.Since(st.ModTime()) >= 45*time.Second {
		return false
	}
	if n.activity.OpenRolloutTurn(path, st) {
		return true
	}
	status := codexdesktop.TurnStatus(path)
	return status == proto.StatusWorking || status == proto.StatusUnknown
}

type ActivityFacts interface {
	CodexHookTurnIn(string) bool
	OpenFiles([]codexdiscovery.Process) (map[int][]string, bool)
	RecentRollouts(string) ([]string, bool)
	OpenRolloutTurn(string, os.FileInfo) bool
	DaemonCLI() string
}
