package codexdaemon

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexrewrite"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

func (n *Registry) TemporaryHome(home string) bool {
	return n.root == "" && !n.allowTempCodexHomes && codexhome.InSystemTemp(home)
}

// matchesSourceID reports whether id is the source's registry key: the raw thread ID in the legacy home or an opaque key in other homes.
func (r *Registry) MatchesSourceID(id string, src Source) bool {
	if r == nil || src.thread == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return codexhome.SourceID(src.home, src.thread, r.config.LegacyHome) == id
}

func (n *Registry) Register(home, thread, path string) string {
	if n == nil || !nodeclient.ValidSessionID(thread) {
		return ""
	}
	return n.RegisterCanonical(canonicalCodexHome(home, n.home), thread, path)
}

func (n *Registry) RegisterAssistant(home, thread, path string) string {
	home = localpath.StripWinExtendedPath(home)
	path = localpath.StripWinExtendedPath(path)
	if !codexrewrite.IsUUID(thread) || path != "" && !codexhome.AssistantRolloutIn(home, path) {
		return ""
	}
	return n.registerPath(home, thread, path, true, os.Stat)
}

// RegisterCanonical registers a rollout when its home has already been resolved.
func (n *Registry) RegisterCanonical(home, thread, path string) string {
	return n.registerPath(home, thread, path, false, os.Stat)
}

func (r *Registry) registerPath(home, thread, path string, assistant bool, stat func(string) (os.FileInfo, error)) string {
	for {
		update := r.resolveSource(home, thread, path, stat)
		id, retry, discovered := r.publishSource(update, assistant)
		if retry {
			continue
		}
		if update.next.home != "" && update.next.home != update.legacy {
			r.noteExternalHomes([]string{update.next.home})
		}
		if discovered {
			r.Remember()
		}
		return id
	}
}

// sourceUpdate keeps the inputs to a path comparison so publication can
// reject a removed home or retry if another registration won during I/O.
type sourceUpdate struct {
	id, legacy string
	patterns   []string
	old, next  Source
	known      bool
}

func (r *Registry) resolveSource(home, thread, path string, stat func(string) (os.FileInfo, error)) sourceUpdate {
	if r == nil || !nodeclient.ValidSessionID(thread) {
		return sourceUpdate{}
	}
	home, path = localpath.StripWinExtendedPath(home), localpath.StripWinExtendedPath(path)
	if home == "" || r.root != "" && !r.scope.SameHome(home) {
		return sourceUpdate{}
	}
	if path != "" && r.scope != nil && !r.scope.AllowsTranscript(path) {
		return sourceUpdate{}
	}
	r.mu.Lock()
	legacy, patterns := r.config.LegacyHome, slices.Clone(r.blockedDirs)
	id := codexhome.SourceID(home, thread, legacy)
	old, known := r.threads[id]
	r.mu.Unlock()
	if r.codexDirBlockedWith(home, legacy, patterns, nil) || r.TemporaryHome(home) {
		return sourceUpdate{}
	}
	chosen := codexhome.ResolveRolloutPath(localpath.StripWinExtendedPath(old.path), path, stat)
	return sourceUpdate{id: id, legacy: legacy, patterns: patterns, old: old, known: known, next: Source{home, thread, chosen}}
}

// publishSource performs only in-memory checks and writes. A refresh holds
// the remote lock across its discarded-start check and this commit.
func (r *Registry) publishSource(u sourceUpdate, assistant bool) (id string, retry, discovered bool) {
	if u.id == "" {
		return "", false, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	current, found := r.threads[u.id]
	if u.known && !found {
		return "", false, false
	}
	if current != u.old || found != u.known || r.config.LegacyHome != u.legacy || !slices.Equal(r.blockedDirs, u.patterns) {
		return "", true, false
	}
	r.threads[u.id] = u.next
	// Publish an assistant's discovered home in the same critical section.
	home := u.next.home
	discovered = assistant && !slices.Contains(r.config.Homes, home)
	if discovered {
		r.config.Homes = append(r.config.Homes, home)
		r.autoHomes[home] = r.autoHomes[home] || !r.configuredHomes[home]
	}
	return u.id, false, discovered
}

// cacheCodexSourcePath updates a thread's cached rollout path when it still matches oldPath, so resolved
// .jsonl.zst paths (or moved/deleted rollouts) are reused directly on subsequent 1s list passes without
// clobbering concurrent updates from discoverCodex or registerCodex.
func (n *Registry) CacheSourcePath(id, oldPath, newPath string) {
	newPath = localpath.StripWinExtendedPath(newPath)
	r := n
	if r == nil || oldPath == newPath {
		return
	}
	if newPath != "" && n.scope != nil && !n.scope.AllowsTranscript(newPath) {
		return
	}
	r.mu.Lock()
	if cur, ok := r.threads[id]; ok && cur.path == oldPath {
		cur.path = newPath
		r.threads[id] = cur
	}
	r.mu.Unlock()
}

func (n *Registry) Source(id string) (Source, bool) {
	r := n
	if r == nil {
		return Source{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.threads[id]
	return s, ok
}

func (n *Registry) Blocked(id string) bool {
	r := n
	if r == nil || id == "" {
		return false
	}
	r.mu.Lock()
	blocked := slices.Contains(r.config.BlockedIDs, id)
	src, known := r.threads[id]
	sameHome := src.home == r.config.LegacyHome
	r.mu.Unlock()
	if blocked {
		return true
	}
	if !known || !sameHome || src.thread != id || !n.people.OtherProduct(id) {
		return false
	}
	r.mu.Lock()
	if !slices.Contains(r.config.BlockedIDs, id) {
		r.config.BlockedIDs = append(r.config.BlockedIDs, id)
	}
	r.mu.Unlock()
	n.Remember()
	return true
}

func (n *Registry) PublicID(home, raw string) string {
	if n == nil || strings.HasPrefix(raw, "c0de-") {
		return raw
	}
	return n.Register(home, raw, "")
}

// codexSessionIDFor is the session of thread in home, by its registered source first.
func (n *Registry) SessionIDFor(home, threadID string) string {
	if threadID == "" || n == nil {
		return threadID
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for id, src := range n.threads {
		if src.thread == threadID && (home == "" || src.home == home) {
			return id
		}
	}
	if home != "" {
		return codexhome.SourceID(home, threadID, n.config.LegacyHome)
	}
	return threadID
}

func (r *Registry) RegisterAppThreads(home, canonical string, threads map[string]appdb.Thread, cursor appdb.Cursor, resolve func(string) (string, error)) {
	r.mu.Lock()
	if cursor.Generation() > 0 && len(r.threads) > 0 && r.appThreadsGen[home] == cursor {
		r.mu.Unlock()
		return
	}
	legacy := r.config.LegacyHome
	existing := make(map[string]Source, len(threads))
	for _, t := range threads {
		if !nodeclient.ValidSessionID(t.ID) {
			continue
		}
		id := codexhome.SourceID(canonical, t.ID, legacy)
		if cur, ok := r.threads[id]; ok {
			existing[t.ID] = cur
		}
	}
	r.mu.Unlock()
	for _, t := range threads {
		if !nodeclient.ValidSessionID(t.ID) {
			continue
		}
		if cur, known := existing[t.ID]; known {
			if cur.path == localpath.StripWinExtendedPath(cur.path) &&
				(t.RolloutPath == "" || appdb.SameOrCompressedRolloutPath(cur.path, t.RolloutPath, home, canonical)) {
				continue
			}
		}
		path := ""
		if t.RolloutPath != "" {
			if resolved, err := resolve(t.RolloutPath); err == nil {
				path = resolved
				if !codexdesktop.PathWithin(path, canonical) {
					// The App names the rollout as it reached its home, which may be through a link (macOS's /var, a
					// linked ~/.codex). The rollout scan registers the same file under the resolved home, so register
					// it resolved too, or the two spellings of one file contend for the chat's path.
					path = localpath.ResolveExisting(path, filepath.EvalSymlinks)
				}
			}
		}
		r.RegisterCanonical(canonical, t.ID, path)
	}
	if cursor.Generation() > 0 {
		r.mu.Lock()
		if r.config.LegacyHome == legacy {
			if r.appThreadsGen == nil {
				r.appThreadsGen = map[string]appdb.Cursor{}
			}
			r.appThreadsGen[home] = cursor
		}
		r.mu.Unlock()
	}
}

// Rollouts is a completed, immutable index generation.
type Rollouts interface{ EachRollout(func(id, path string)) }

func (r *Registry) RegisterRollouts(home string, snap Rollouts) {
	if r == nil {
		return
	}
	r.mu.Lock()
	current := len(r.threads) > 0 && r.rolloutSnaps[home] == snap
	r.mu.Unlock()
	if current {
		return
	}
	canonical := canonicalCodexHome(home, r.home)
	var pending []Source
	// Iterate the caller-owned snapshot without holding the pool lock.
	snap.EachRollout(func(thread, path string) {
		r.mu.Lock()
		id := codexhome.SourceID(canonical, thread, r.config.LegacyHome)
		src, found := r.threads[id]
		r.mu.Unlock()
		if !found || src.home != canonical || src.thread != thread || src.path != path {
			pending = append(pending, Source{canonical, thread, path})
		}
	})
	for _, f := range pending {
		r.RegisterCanonical(canonical, f.thread, f.path)
	}
	r.mu.Lock()
	if r.rolloutSnaps == nil {
		r.rolloutSnaps = map[string]Rollouts{}
	}
	r.rolloutSnaps[home] = snap
	r.mu.Unlock()
}
