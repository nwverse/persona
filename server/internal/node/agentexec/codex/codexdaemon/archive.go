package codexdaemon

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexrewrite"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/transcript"
)

// ResolveStopSource resolves the Codex source for a session.info stop check.
// Unregistered opaque c0de-<32 hex> IDs without a transcript path take the opaque path.
func (r *Registry) ResolveStopSource(id, path string) (src Source, registered, opaqueUnregistered, ok bool) {
	if r == nil {
		return Source{}, false, false, false
	}
	src, registered = r.Source(id)
	opaqueUnregistered = !registered && path == "" && codexhome.IsOpaqueSourceID(id)
	if opaqueUnregistered {
		return src, false, true, true
	}
	if !registered {
		src = NewSource(r.LegacyHome(), id, "")
	}
	if !codexrewrite.IsUUID(src.Thread()) || src.Home() == "" || !r.MatchesSourceID(id, src) {
		return Source{}, registered, false, false
	}
	return src, registered, false, true
}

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

// OpaqueArchivePeers checks that hub inventory is handed, no home is blocked, id is
// unregistered and unheld by any live rollout, and every configured server is connected.
// homes contains active configured non-legacy homes; pruned contains retired non-legacy
// homes for read-only disk absence, writer-lock, and runtime thread-hold verification.
func (r *Registry) OpaqueArchivePeers(id string) (peers map[string]*Remote, legacy string, homes, pruned []string, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.handed || r.liveRollouts[id] != "" || len(r.blockedDirs) > 0 {
		return nil, "", nil, nil, false
	}
	if _, registered := r.threads[id]; registered {
		return nil, "", nil, nil, false
	}
	legacy = r.config.LegacyHome
	if legacy == "" {
		return nil, "", nil, nil, false
	}
	for _, spec := range r.config.Servers {
		if r.remotes[spec.ID] == nil || r.remotes[spec.ID].Spec() != spec {
			return nil, "", nil, nil, false
		}
	}
	peers = make(map[string]*Remote, len(r.remotes))
	for key, c := range r.remotes {
		peers[key] = c
	}
	active := map[string]bool{}
	for _, h := range r.config.Homes {
		if h != "" && h != legacy && !active[h] {
			active[h] = true
			homes = append(homes, h)
		}
	}
	for h := range r.prunedHomes {
		if h != "" && h != legacy && !active[h] {
			pruned = append(pruned, h)
		}
	}
	slices.Sort(pruned)
	return peers, legacy, homes, pruned, true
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

// OpaqueArchiveReader refuses to probe an owner that is not ready or tracks a thread or ask matching opaque id.
func (c *Remote) OpaqueArchiveReader(id, legacy string) func(context.Context, string, any, any) error {
	c.mu.Lock()
	wire, ready, home := c.wire, c.ready, c.spec.Home
	tracked := false
	for raw, t := range c.threads {
		if t.publicID == id || codexhome.SourceID(home, raw, legacy) == id {
			tracked = true
			break
		}
	}
	if !tracked {
		for _, ask := range c.asks {
			if ask != nil && codexhome.SourceID(home, ask.thread, legacy) == id {
				tracked = true
				break
			}
		}
	}
	c.mu.Unlock()
	if !ready || wire == nil || tracked {
		return nil
	}
	return wire.Call
}

// ResolveOpaqueTranscript resolves an opaque c0de- transcript across configured non-legacy homes
// for ordinary history reads and reports whether every non-absent home could be probed.
func (r *Registry) ResolveOpaqueTranscript(id string, lookup *codexhistory.OpaqueLookup,
	homeUnavailable func(string) bool, markUnavailable func(string, codexhome.HomeFailure)) (string, bool) {
	if r == nil || r.index == nil || lookup == nil || len(id) != len("c0de-")+32 || !nodeclient.ValidSessionID(id) {
		return "", false
	}
	cfg := r.Inventory()
	var homes []string
	skippedUnavailable := false
	for _, configured := range cfg.Homes {
		home := canonicalCodexHome(configured, r.home)
		if home == "" || home == cfg.LegacyHome {
			continue
		}
		if (homeUnavailable != nil && homeUnavailable(home)) || r.index.Stalled(home) {
			skippedUnavailable = true
			continue
		}
		if r.index.KnownAbsent(home) {
			continue
		}
		homes = append(homes, home)
	}
	deadline := time.Now().Add(r.index.ListBudget())
	scanUnavailable := false
	scan := func(home string) ([]string, bool) {
		paths, failure := r.index.ProbeWithFailure(home, deadline, func() []string {
			return lookup.ScanPatterns(home)
		})
		if failure.Reason() != "" {
			scanUnavailable = true
			if markUnavailable != nil {
				markUnavailable(home, failure)
			}
			return nil, true
		}
		return paths, false
	}
	return lookup.Resolve(id, cfg.LegacyHome, homes, scan, !skippedUnavailable), !skippedUnavailable && !scanUnavailable
}

// ThreadUnheld checks every app-server for src's home, including unlisted loaded
// threads, while fencing reconnects, runtime holds, writer locks, and writers.
func (r *Registry) ThreadUnheld(ctx context.Context, id string, src Source,
	runtimeHeld func() bool, lockHeld func(Source) bool, writersClear func() bool) bool {
	if r == nil {
		return false
	}
	return unloadedOnPeers(ctx, func() (map[string]*Remote, bool) {
		if runtimeHeld != nil && runtimeHeld() {
			return nil, false
		}
		return r.ArchivePeers(id, src)
	}, func(c *Remote) func(context.Context, string, any, any) error {
		return c.ArchiveReader(src.Thread())
	}, func(_ *Remote, loaded string) bool {
		return loaded == src.Thread()
	}, func() bool {
		return (lockHeld == nil || !lockHeld(src)) && (writersClear == nil || writersClear())
	}, func() bool {
		return lockHeld == nil || !lockHeld(src)
	})
}

// OpaqueUnheld proves an unregistered opaque c0de-<32 hex> session with no rollout on disk is
// not held by any runtime, remote app-server, writer lock, or live external-home process.
// retainedHomes supplies process-resident external homes (surviving hub reconnects) that are
// included in read-only rollout absence, writer-lock, and runtime-hold checks without re-registering.
func (r *Registry) OpaqueUnheld(ctx context.Context, id string, retainedHomes []string,
	runtimeHeld func(legacy string, homes []string) bool,
	lockHeld func(Source) bool,
	writersOverride func(Source) (bool, bool)) bool {
	if r == nil || !codexhome.IsOpaqueSourceID(id) {
		return false
	}
	var legacy string
	var homes, readonlyHomes, allHomes []string
	var peers map[string]*Remote
	first := true
	return unloadedOnPeers(ctx, func() (map[string]*Remote, bool) {
		p, leg, h, pruned, ok := r.OpaqueArchivePeers(id)
		if !ok {
			return nil, false
		}
		ro := mergeReadonlyHomes(leg, h, pruned, retainedHomes)
		all := append(slices.Clone(h), ro...)
		if runtimeHeld != nil && runtimeHeld(leg, all) {
			return nil, false
		}
		if first {
			peers, legacy, homes, readonlyHomes, allHomes = p, leg, h, ro, all
			first = false
		} else if leg != legacy || !slices.Equal(homes, h) || !slices.Equal(readonlyHomes, ro) {
			return nil, false
		}
		return p, true
	}, func(c *Remote) func(context.Context, string, any, any) error {
		return c.OpaqueArchiveReader(id, legacy)
	}, func(c *Remote, loaded string) bool {
		return codexhome.SourceID(c.spec.Home, loaded, legacy) == id
	}, func() bool {
		if !r.opaqueHomesComplete(id, legacy, homes, readonlyHomes) {
			return false
		}
		if r.opaqueWriterLockHeld(id, legacy, allHomes, lockHeld) {
			return false
		}
		return r.opaqueWritersClear(id, legacy, homes, peers, writersOverride)
	}, func() bool {
		return r.opaqueHomesComplete(id, legacy, homes, readonlyHomes) && !r.opaqueWriterLockHeld(id, legacy, allHomes, lockHeld)
	})
}

func mergeReadonlyHomes(legacy string, active, pruned, retained []string) []string {
	seen := make(map[string]bool, len(active)+len(pruned)+len(retained))
	for _, h := range active {
		seen[h] = true
	}
	var out []string
	for _, group := range [][]string{pruned, retained} {
		for _, h := range group {
			if h == "" || h == legacy || seen[h] {
				continue
			}
			seen[h] = true
			out = append(out, h)
		}
	}
	slices.Sort(out)
	return out
}

func unloadedOnPeers(ctx context.Context, snapshot func() (map[string]*Remote, bool),
	reader func(*Remote) func(context.Context, string, any, any) error,
	matches func(*Remote, string) bool, noWriters, afterProbes func() bool) bool {
	peers, ok := snapshot()
	if !ok || !noWriters() {
		return false
	}
	for _, peer := range peers {
		call := reader(peer)
		if call == nil {
			return false
		}
		ids, err := ListLoadedThreads(ctx, call)
		if err != nil {
			return false
		}
		seen := map[string]bool{}
		for _, id := range ids {
			if matches(peer, id) || !nodeclient.ValidSessionID(id) || seen[id] {
				return false
			}
			seen[id] = true
		}
	}
	if afterProbes != nil && !afterProbes() {
		return false
	}
	after, ok := snapshot()
	if !ok || !maps.Equal(peers, after) {
		return false
	}
	for _, peer := range after {
		if reader(peer) == nil {
			return false
		}
	}
	return ctx.Err() == nil
}

func (r *Registry) opaqueHomesComplete(id, legacy string, homes, readonlyHomes []string) bool {
	if len(homes) == 0 && len(readonlyHomes) == 0 {
		return true
	}
	if r.index == nil {
		return false
	}
	budget := r.index.ListBudget()
	if r.homes != nil {
		budget = r.homes.CodexHomeListBudget()
	}
	deadline := time.Now().Add(budget)
	checkHome := func(home string, allowIndex bool) bool {
		if r.index.Stalled(home) {
			return false
		}
		var absent, homeExists bool
		_, failure := r.index.ProbeWithFailure(home, deadline, func() []string {
			absent, homeExists = codexhistory.VerifyOpaqueRolloutAbsent(home, legacy, id, transcript.OpenRollout)
			return nil
		})
		if failure.Reason() != "" || !absent {
			return false
		}
		if allowIndex && homeExists {
			if r.index.KnownAbsent(home) {
				r.index.Forget([]string{home})
			}
			if r.homes != nil && !r.homes.IndexCodexHome(home, deadline) {
				return false
			}
		}
		return true
	}
	for _, home := range homes {
		if !checkHome(home, true) {
			return false
		}
	}
	for _, home := range readonlyHomes {
		if !checkHome(home, false) {
			return false
		}
	}
	return true
}

func (r *Registry) opaqueWriterLockHeld(id, legacy string, homes []string, lockHeld func(Source) bool) bool {
	if lockHeld == nil {
		return true
	}
	if lockHeld(NewSource("", id, "")) {
		return true
	}
	for _, home := range homes {
		entries, err := os.ReadDir(filepath.Join(home, "thread-writer-locks"))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return true
		}
		for _, e := range entries {
			thread, ok := strings.CutSuffix(e.Name(), ".lock")
			if !ok || thread == "" {
				continue
			}
			if codexhome.SourceID(home, thread, legacy) == id && lockHeld(NewSource(home, thread, "")) {
				return true
			}
		}
	}
	return false
}

func (r *Registry) opaqueWritersClear(id, legacy string, homes []string, peers map[string]*Remote, writersOverride func(Source) (bool, bool)) bool {
	if writersOverride != nil {
		if clear, handled := writersOverride(NewSource("", id, "")); handled {
			return clear
		}
	}
	if r.activity == nil {
		return false
	}
	hostproc.InvalidateProcSnapshot()
	procs, complete := r.Scan()
	files, read := r.activity.OpenFiles(procs)
	if !complete || !read {
		return false
	}
	for _, p := range procs {
		home := canonicalCodexHome(cmp.Or(p.Home, r.defaultHome()), r.home)
		if home == "" {
			return false
		}
		if home == legacy {
			for _, openPath := range files[p.PID] {
				if !codexdesktop.PathWithin(openPath, legacy) {
					return false
				}
			}
			continue
		}
		if !slices.Contains(homes, home) || r.DirBlocked(home, nil) || p.Desktop || p.Endpoint == "stdio://" {
			return false
		}
		if p.Endpoint != "" && p.Endpoint != "off" {
			endpoint := codexhome.RegistryEndpoint(home, codexhome.ResolvedEndpoint(home, p.Endpoint, codexhome.ControlEndpoint(home)))
			covered := false
			for _, c := range peers {
				if spec := c.Spec(); spec.Home == home && spec.Endpoint == endpoint {
					covered = true
					break
				}
			}
			if !covered {
				return false
			}
			for _, openPath := range files[p.PID] {
				if !codexdesktop.PathWithin(openPath, home) {
					return false
				}
				thread, ok := codexhistory.ResolveRolloutThreadStrict(openPath, transcript.OpenRollout)
				if !ok || codexhome.SourceID(home, thread, legacy) == id {
					return false
				}
			}
			continue
		}
		openPaths := files[p.PID]
		if len(openPaths) == 0 {
			return false
		}
		for _, openPath := range openPaths {
			if !codexdesktop.PathWithin(openPath, home) {
				return false
			}
			thread, ok := codexhistory.ResolveRolloutThreadStrict(openPath, transcript.OpenRollout)
			if !ok || codexhome.SourceID(home, thread, legacy) == id {
				return false
			}
		}
	}
	return true
}
