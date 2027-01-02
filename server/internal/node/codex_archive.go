package node

import (
	"context"
	"errors"
	"os"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/resident/sessionlist"
)

func resolveCodexRolloutPath(path string, pass *sessionlist.Files) (string, error) {
	return nodekit.ResolveCodexRolloutPath(localpath.StripWinExtendedPath(path), pass.PathPresence)
}

// The registry remembers routing identities, not whether a conversation is still
// listed. Reconcile moved rollouts before consulting stale Desktop/remote caches.
// Keep archived transcripts addressable by ID without advertising them as agents.
// pass (listRound) shares the rollout lookup and each directory's resolved path for the threads beside it.
func (n *Node) listedCodexSource(id string, src codexdaemon.Source, pass *codexRound) (codexdaemon.Source, bool) {
	origPath := src.Path()
	if src.Path() != "" {
		if !pass.rolloutReadReady(src.Home()) {
			return src, false
		}
		resolved, err := resolveCodexRolloutPath(src.Path(), pass.rolloutFacts().files())
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				n.logf("codex inventory: stat %s: %v", src.Thread(), err)
				return src, true
			}
			src = src.WithPath(codexhistory.RolloutPathIn(src.Home(), src.Thread(), pass.rolloutFacts().reads()))
		} else {
			src = src.WithPath(resolved)
		}
	} else {
		src = src.WithPath(codexhistory.RolloutPathIn(src.Home(), src.Thread(), pass.rolloutFacts().reads()))
	}
	if pass.rolloutFacts().reads().HomeUnavailable(src.Home()) {
		return src, false
	}
	// A missed path during refresh is inconclusive. Keep the registry path for revalidation on the next pass.
	if src.Path() != origPath && (src.Path() != "" || !pass.rolloutFacts().reads().RefreshingRollouts(src.Home())) {
		n.codexPool.CacheSourcePath(id, origPath, src.Path())
	}
	if n.codexSourceArchived(id, src, pass) {
		return src, false
	}
	if src.Path() != "" {
		return src, true
	}
	// A live app-server thread may not have written a rollout yet. A remembered
	// identity alone (after deletion or disconnection) is not an offline session.
	if _, _, err := n.codexPool.Owner(id); err != codexdaemon.ErrNoOwner {
		return src, true
	}
	// Nor is one without a rollout, unless the Codex App's sidebar lists it and its database has it (codex_appdb.go).
	_, app := codexAppThreadOfIn(src, pass.rolloutFacts())
	return src, app
}

func codexPathArchived(home, path string, pass *sessionlist.Files) bool {
	return nodekit.CodexPathArchived(home, path, pass.Stat, pass.RealPath)
}

// codexSourceArchived reports whether Codex has archived src (rollout moved to archived_sessions,
// state_*.sqlite archived != 0, or app-server thread/archived notification).
func (n *Node) codexSourceArchived(id string, src codexdaemon.Source, pass *codexRound) bool {
	files := pass.rolloutFacts().files()
	if codexPathArchived(src.Home(), src.Path(), files) {
		if pass != nil {
			pass.questionArchives.Rollout(id, src.Path(), files.Stat)
		}
		return true
	}
	if _, thread, err := n.codexPool.Owner(id); err == nil && thread.Archived() {
		if pass != nil {
			pass.questionArchives.Confirm(id, thread.ArchivedAt())
		}
		return true
	}
	return pass.archivedInDB(src.Home(), src.Thread())
}

// codexSessionArchived reports whether Codex has archived session id without blocking on unavailable homes.
func (n *Node) codexSessionArchived(id string, pass *codexRound) bool {
	if _, t, err := n.codexPool.Owner(id); err == nil && t.Archived() {
		return true
	}
	src, _ := n.codexPool.Source(id)
	home, thread, path := src.Home(), src.Thread(), src.Path()
	if home == "" {
		home = canonicalCodexHomeIn(n.codexHome(), n.home, pass.rolloutFacts().files())
		thread = id
	}
	if home == "" || pass.rolloutFacts().reads().HomeUnavailable(home) {
		return false
	}
	if pass.archivedInDB(home, thread) {
		return true
	}
	if path != "" {
		if resolved, err := resolveCodexRolloutPath(path, pass.rolloutFacts().files()); err == nil {
			path = resolved
		} else {
			path = codexhistory.RolloutPathIn(home, thread, pass.rolloutFacts().reads())
		}
	} else {
		path = codexhistory.RolloutPathIn(home, thread, pass.rolloutFacts().reads())
	}
	return codexPathArchived(home, path, pass.rolloutFacts().files())
}

// An archive can still be loaded. Check the actual app-server lists, including
// threads filtered from the display, and fence reconnects across the probe.
func (n *Node) codexThreadUnheld(ctx context.Context, id string, src codexdaemon.Source) bool {
	return n.codexStopUnheld(ctx, id, src, false)
}

func (n *Node) codexStopUnheld(ctx context.Context, id string, src codexdaemon.Source, opaqueUnregistered bool) bool {
	probe := n.handoff().OS
	lockHeld := func(s codexdaemon.Source) bool { return probe.Held(s, n.inspectRound(nil)) }
	if !opaqueUnregistered {
		return n.codexPool.ThreadUnheld(ctx, id, src, func() bool { return n.runtimes.HoldsNativeThread(id, src.Thread()) },
			lockHeld, func() bool { writers, err := probe.Writers(src); return err == nil && len(writers) == 0 })
	}
	var writersOverride func(codexdaemon.Source) (bool, bool)
	if n.writerSystem != nil {
		writersOverride = func(s codexdaemon.Source) (bool, bool) {
			w, err := probe.Writers(s)
			return err == nil && len(w) == 0, true
		}
	}
	return n.codexPool.OpaqueUnheld(ctx, id, n.runtimes.RetainedCodexHomes(),
		func(legacy string, homes []string) bool { return n.runtimes.HoldsCodexThread(id, "", legacy, homes) }, lockHeld, writersOverride)
}
