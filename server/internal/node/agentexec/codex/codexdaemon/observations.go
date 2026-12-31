package codexdaemon

import (
	"maps"
	"slices"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/proto"
)

func (r *Registry) RouteSources() (map[string]Source, []*Remote) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.threads), slices.Collect(maps.Values(r.remotes))
}
func (c *Remote) LoadedThreads() map[string]Thread {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.ready {
		return nil
	}
	return maps.Clone(c.threads)
}
func (r *Registry) Connections() (map[string]*Remote, proto.CodexConfig) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.remotes), codexhome.CloneConfig(r.config)
}
func (r *Registry) OtherTranscript(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.claudeIDs[id]
}
func (r *Registry) PaneHomes(pane string) (string, []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.byPane[pane], slices.Clone(r.config.Homes)
}
func (r *Registry) BindPane(pane, home string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.byPane == nil {
		r.byPane = map[string]string{}
	}
	r.byPane[pane] = home
}
func (r *Registry) PaneProcess(pane string) (int, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.byPanePID[pane], r.byPanePIDStart[pane]
}
func (r *Registry) ProcessPanes(pid int) map[string]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var matches map[string]string
	for pane, p := range r.byPanePID {
		if p == pid {
			if matches == nil {
				matches = map[string]string{}
			}
			matches[pane] = r.byPanePIDStart[pane]
		}
	}
	return matches
}
func (r *Registry) ReadyHome(home string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.handed && !r.dirBlockedLocked(home) && slices.Contains(r.config.Homes, home)
}
func (r *Registry) AssistantMiss(id string) (codexhome.AssistantMiss, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.assistantMisses.Get(id)
}
func (r *Registry) RecordAssistantMiss(id string, miss codexhome.AssistantMiss) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.assistantMisses.Put(id, miss)
}
func (r *Registry) HerdrOwner(pane, reported, bound string, titleNamed bool, home string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	paneHome := r.byPane[pane]
	var boundHome string
	boundOK, boundUsable := false, false
	if reported == "" && bound != "" {
		if s, ok := r.threads[bound]; ok {
			boundOK = true
			boundUsable = s.path != "" || bound != s.thread
			boundHome = s.home
		}
	}
	var matches []codexhome.OwnerThread
	if reported != "" {
		for _, s := range r.threads {
			if s.thread == reported && s.path != "" {
				matches = append(matches, codexhome.NewOwnerThread(s.home, s.thread, s.path))
			}
		}
	}

	decision := codexhome.ResolveHerdrOwner(codexhome.NewHerdrOwnerFacts(
		paneHome, boundHome, boundOK, boundUsable, matches, reported == "",
		len(r.config.Homes) > 1, titleNamed, home))
	return decision.Home(), decision.Verified()
}
func (r *Registry) ObservedHomes() (string, []string) {
	r.mu.Lock()
	legacy := r.config.LegacyHome
	homes := slices.Clone(r.config.Homes)
	for _, h := range r.byPane {
		if h != "" && !slices.Contains(homes, h) {
			homes = append(homes, h)
		}
	}
	r.mu.Unlock()
	return legacy, homes
}
func (n *Registry) ServerActive(src Source) bool {
	var remotes []*Remote
	n.mu.Lock()
	for _, spec := range n.config.Servers {
		if spec.Home == src.home && (n.remotes[spec.ID] == nil || n.remotes[spec.ID].Spec() != spec) {
			n.mu.Unlock()
			return true
		}
	}
	for _, c := range n.remotes {
		if c.spec.Home == src.home {
			remotes = append(remotes, c)
		}
	}
	n.mu.Unlock()
	seen := false
	for _, c := range remotes {
		c.mu.Lock()
		t, tracked := c.threads[src.thread]
		ready := c.ready
		c.mu.Unlock()
		if !ready || tracked && (seen || localws.CodexThreadBusy(t.provisional, t.Turn(), t.startingPersonaTurn, t.plan != nil, t.Status(), c.HasThreadAsk(src.thread))) {
			return true
		}
		seen = seen || tracked
	}
	return false
}

// AssistantObserver reads an independently owned app-server without enrolling it in the pool.
func AssistantObserver(key, generation string, c Wire) *Remote {
	return &Remote{spec: proto.CodexServer{ID: key}, generation: generation, wire: c, ready: true}
}

// BoundHomes excludes configured and historical homes without an observed pane.
func (r *Registry) BoundHomes() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Collect(maps.Values(r.byPane))
}

// PaneProcesses snapshots process IDs and their start marks from one scan.
func (r *Registry) PaneProcesses() (map[string]int, map[string]string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.byPanePID), maps.Clone(r.byPanePIDStart)
}
