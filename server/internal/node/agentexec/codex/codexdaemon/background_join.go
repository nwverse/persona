package codexdaemon

import (
	"context"
	"errors"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
)

// Background join throttling and retry backoff (#13578): cap concurrent joins per app-server so an app-server restart
// with hundreds of resumable panes never stampedes the daemon, and space retries with capped exponential backoff + jitter.
const (
	joinRetry    = 30 * time.Second
	joinRetryMax = 5 * time.Minute
)

func (n *Registry) ExitedIdle(id string, t Thread) bool {
	return n != nil && n.exits.IsExited(id) &&
		ThreadIsIdle(t.status, t.turn, t.startingPersonaTurn, t.plan != nil && t.plan.phoneTurn)
}

func (n *Registry) codexThreadServerInfo(id string) (serverID, home string) {
	if c, _, err := n.Owner(id); err == nil {
		return c.spec.ID, c.spec.Home
	}
	if n == nil {
		return "", ""
	}
	n.mu.Lock()
	serverID = n.config.Joined[id]
	if src, ok := n.threads[id]; ok {
		home = src.home
	}
	n.mu.Unlock()
	return serverID, home
}

func (n *Registry) codexReleaseTarget(id, serverID, home string) ReleaseTarget {
	r := n
	if r == nil {
		return NewReleaseTarget(false, serverID, "", true, true, false)
	}
	src, hasSrc := n.Source(id)
	if hasSrc && home == "" {
		home = src.home
	}
	// Copy registry metadata and remote pointers under r.mu, then release r.mu before
	// locking any codexRemote.mu (matching codexSourceOwner's lock order to avoid ABBA deadlock).
	r.mu.Lock()
	if serverID == "" {
		serverID = r.config.Joined[id]
	}
	remotes := make([]*Remote, 0, len(r.remotes))
	serverHomes := make(map[string]string, len(r.config.Servers)+len(r.remotes))
	for _, s := range r.config.Servers {
		serverHomes[s.ID] = s.Home
	}
	for sid, c := range r.remotes {
		serverHomes[sid] = c.spec.Home
		remotes = append(remotes, c)
	}
	r.mu.Unlock()

	probes := make([]RemoteProbe, 0, len(remotes))
	for _, c := range remotes {
		c.mu.Lock()
		t, hasThread := Thread{}, false
		inLoaded, releasable := false, false
		if hasSrc {
			t, hasThread = c.threads[src.thread]
			inLoaded = c.release.HasLoaded(src.thread)
			if hasThread {
				releasable = c.threadReleasableLocked(t)
			}
		}
		probes = append(probes, NewRemoteProbe(c.spec.ID, c.spec.Home, c.generation,
			c.ready && c.wire != nil, c.release.LoadedFresh(), hasThread, t.provisional, inLoaded, releasable))
		c.mu.Unlock()
	}
	return EvaluateReleaseProbes(serverID, home, hasSrc, serverHomes, probes)
}

func (n *Registry) releaseCodexThreads(ctx context.Context) {
	if n == nil || ctx.Err() != nil {
		return
	}
	due := n.exits.PlanRelease(n.exits.Now(), n.codexReleaseTarget)
	if len(due) == 0 {
		return
	}
	byRemote := map[*Remote][]string{}
	for _, id := range due {
		if c, t, err := n.Owner(id); err == nil && c.threadReleasable(t) {
			byRemote[c] = append(byRemote[c], id)
		}
	}
	for c, batch := range byRemote {
		c.enqueueBackgroundReleases(batch)
	}
}

func (n *Registry) dismissExitedCodexArtifacts(ids []string) {
	if n == nil || len(ids) == 0 {
		return
	}
	for _, id := range ids {
		if c, _, err := n.Owner(id); err == nil {
			c.dismissExitedStaleInteractions(id)
		}
	}
}

func (n *Registry) ObserveExitsWith(view panes.View, guessed, unknown map[string]string) []string {
	if n == nil {
		return nil
	}
	ids, live := CollectLiveCodexThreads(view.Agents(), guessed, unknown, codexask.IsWaitID, n.codexThreadServerInfo)
	if newlyExited := n.exits.Observe(live, n.exits.Now(), n.codexThreadServerInfo); len(newlyExited) > 0 {
		forgot := false
		n.mu.Lock()
		for _, id := range newlyExited {
			if _, ok := n.config.Joined[id]; ok {
				delete(n.config.Joined, id)
				forgot = true
			}
		}
		n.mu.Unlock()
		n.dismissExitedCodexArtifacts(newlyExited)
		if forgot {
			n.Remember()
		}
		n.Notify()
	}
	return ids
}

// joinCodexPanes enqueues, on each owning app-server's bounded background worker pool, every live Codex pane whose
// thread runs on a connected app-server and is not joined yet, plus active or blocked threads on connected app-servers.
// Failed joins back off with jitter before retrying. It also observes exited Codex panes and releases idle exited
// daemon threads after the exit grace period.
func (n *Registry) JoinPanes(ctx context.Context, ids []string) {
	if n == nil || ctx.Err() != nil {
		return
	}

	n.releaseCodexThreads(ctx)
	n.mu.Lock()
	remotes := slices.Collect(maps.Values(n.remotes))
	n.mu.Unlock()
	for _, c := range remotes {
		c.mu.Lock()
		for _, t := range c.threads {
			if c.ready && !t.joined && (t.status == proto.StatusWorking || t.status == proto.StatusBlocked) {
				ids = append(ids, t.publicID)
			}
		}
		c.mu.Unlock()
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if len(ids) == 0 {
		return
	}
	byRemote := map[*Remote][]string{}
	for _, id := range ids {
		if n.exits.IsExited(id) {
			continue
		}
		c, t, err := n.Owner(id)
		if err != nil || t.joined || !n.joins.Due(id, time.Now(), joinRetry) {
			continue
		}
		byRemote[c] = append(byRemote[c], id)
	}
	for c, batch := range byRemote {
		c.enqueueBackgroundJoins(batch)
	}
}
func (n *Registry) ObserveExits(tracker *codexhome.PaneTracker) []string {
	if n == nil {
		return nil
	}
	view := n.panes.View()
	guessed, unknown := tracker.Provenance()
	return n.ObserveExitsWith(view, guessed, unknown)
}

// Route says how Persona reaches a live Codex pane now, and why when it is the terminal.
func (n *Registry) Route(id string, state *record.Store, argvFor func(string) ([]string, bool)) (route, note string) {
	_, t, err := n.Owner(id)
	switch {
	case err == nil:
		return RouteDecision(NewRouteFacts(t.Joined(), t.Parent(), n.joinNote(id), false, "", "", ""))
	case errors.Is(err, ErrNoOwner):
		launcher, flag := "", ""
		if st, ok := state.Get(id); ok && st.Launcher() != "" {
			launcher = st.Launcher()
			if argv, ok := argvFor(st.Launcher()); ok {
				flag = codexstart.OwnProcess(argv)
			}
		}
		return RouteDecision(NewRouteFacts(false, "", "", true, launcher, flag, ""))
	default:
		return RouteDecision(NewRouteFacts(false, "", "", false, "", "", err.Error()))
	}
}
