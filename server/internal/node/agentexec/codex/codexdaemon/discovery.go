package codexdaemon

import (
	"cmp"
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Registry) Discover() {
	if n.root != "" {
		return
	}
	r := n
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.config.Discovery != nil && !*r.config.Discovery {
		r.mu.Unlock()
		return
	}
	r.writerScan++
	writerScan := r.writerScan
	writers := codexhome.NewWriterScan(writerScan)
	r.mu.Unlock()
	found, complete := r.Scan()
	found = slices.DeleteFunc(slices.Clone(found), func(process codexdiscovery.Process) bool {
		return n.discovery.ProbeDir(filepath.ToSlash(process.Home))
	})
	byPane := map[string]string{}
	byPanePID := map[string]int{}
	byPanePIDStart := map[string]string{}
	for _, p := range found {
		if n.discovery.SessionBlocked(p.HerdrSession) {
			continue
		}
		home := canonicalCodexHome(cmp.Or(p.Home, n.defaultHome()), n.home)
		if home == "" || n.TemporaryHome(home) {
			continue
		}
		blocked := n.DirBlocked(home, nil)
		writers.Observe(home, blocked, p.Desktop, p.Endpoint)
		if blocked {
			continue
		}
		var pane string
		switch {
		case p.Pane != "":
			pane = n.discovery.ObservedPane(p.Pane, p.HerdrSession)
		case p.HerdrCore != "":
			pane = host.PaneRef{Kind: host.HerdrCore, ID: p.HerdrCore}.String()
		case p.TernPane != "":
			pane = host.PaneRef{Kind: host.Tern, ID: p.TernPane}.String()
		}
		if pane != "" && (p.Endpoint == "" || byPane[pane] == "") {
			byPane[pane] = home
		}
		if p.Endpoint == "" && p.PID > 0 {
			pidPane := pane
			if pidPane == "" && p.OrcaPane != "" {
				pidPane = host.PaneRef{Kind: host.Orca, ID: p.OrcaPane}.String()
			}
			if pidPane != "" {
				byPanePID[pidPane] = p.PID
				if start := n.discovery.ProcessStart(p.PID); start != "" {
					byPanePIDStart[pidPane] = start
				}
			}
		}
	}
	claudeIDs := map[string]bool{}
	for _, path := range n.discovery.OtherTranscripts() {
		claudeIDs[strings.TrimSuffix(filepath.Base(path), ".jsonl")] = true
	}
	r.mu.Lock()
	if writerScan != r.writerScan {
		r.mu.Unlock()
		return
	}
	r.claudeIDs = claudeIDs
	r.mu.Unlock()
	changed := false
	rollouts, filesComplete := n.activity.OpenFiles(found)
	complete = complete && filesComplete
	for pid, paths := range rollouts {
		for _, p := range found {
			if p.PID != pid {
				continue
			}
			home := canonicalCodexHome(cmp.Or(p.Home, n.defaultHome()), n.home)
			if n.DirBlocked(home, nil) || n.TemporaryHome(home) {
				continue
			}
			for _, path := range paths {
				if !codexdesktop.PathWithin(path, home) { // Windows paths do not tell case apart (codex_desktop.go)
					continue
				}
				if thread := codexhistory.RolloutThreadID(home, path); thread != "" {
					if n.discovery.SessionBlocked(p.HerdrSession) {
						id := n.PublicID(home, thread)
						if !n.discovery.KeepThread(id, p.HerdrSession) {
							continue
						}
					}
					id := n.Register(home, thread, path)
					writers.Hold(id, home, p.Endpoint, p.HasTakeoverTerminal())
				}
			}
		}
	}
	r.mu.Lock()
	snapshot, ok := writers.Finish(r.writerScan, complete, r.liveRollouts, r.stdioHomes, r.desktopHomes, r.liveHomeProcs)
	if !ok {
		r.mu.Unlock()
		return
	}
	r.writers = snapshot
	r.liveRollouts, r.liveEndpoints, r.liveCanQuit = writers.Holders, writers.Endpoints, writers.CanQuit
	r.byPane = byPane
	r.byPanePID = byPanePID
	r.byPanePIDStart = byPanePIDStart
	r.liveHomeProcs = writers.Procs
	for _, h := range writers.Homes {
		if !slices.Contains(r.foundHomes, h) {
			r.foundHomes = append(r.foundHomes, h)
		}
	}
	r.stdioHomes = writers.Stdio
	r.desktopHomes = writers.Desktop
	r.mu.Unlock()
	var observedHomes []string
	for _, p := range found {
		if n.discovery.SessionBlocked(p.HerdrSession) {
			continue
		}
		home := canonicalCodexHome(cmp.Or(p.Home, n.defaultHome()), n.home)
		if home == "" || n.DirBlocked(home, nil) || n.TemporaryHome(home) {
			continue
		}
		endpoint := codexhome.RegistryEndpoint(home, codexhome.ResolvedEndpoint(home, p.Endpoint, codexhome.ControlEndpoint(home)))
		r.mu.Lock()
		if !n.dirBlockedLocked(home) {
			if !slices.Contains(r.config.Homes, home) {
				r.config.Homes = append(r.config.Homes, home)
				changed = true
				r.autoHomes[home] = r.autoHomes[home] || !r.configuredHomes[home]
			}
			observedHomes = append(observedHomes, home)
			changed = codexhome.DiscoverServer(&r.config, home, endpoint) || changed
		}
		r.mu.Unlock()
	}
	r.noteExternalHomes(observedHomes)
	if n.pruneStaleCodexHomes(time.Now(), complete, nil) {
		changed = true
	}
	cfg := n.Inventory()
	// Existing official control sockets are discoverable without starting a daemon.
	deadline := time.Now().Add(n.homes.CodexHomeListBudget())
	for _, home := range cfg.Homes {
		if n.DirBlocked(home, nil) || n.TemporaryHome(home) || !n.homes.CodexHomeReadable(home, deadline) {
			continue
		}
		if SocketGone(home, nil) != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			err := n.HealDaemonSocket(ctx, home)
			cancel()
			if err != nil {
				continue
			}
		}
		socket := filepath.Join(home, "app-server-control", "app-server-control.sock")
		// 0.163's socket is an alias to one in a shared private directory (SocketPath).
		if p, err := SocketPath(socket); err != nil {
			continue
		} else if st, err := os.Lstat(p); err == nil && st.Mode()&os.ModeSocket != 0 {
			r.mu.Lock()
			changed = codexhome.DiscoverServer(&r.config, home, "unix://"+socket) || changed
			r.mu.Unlock()
		}
	}
	if changed {
		n.Remember()
	}
}

// pruneStaleCodexHomes forgets automatically discovered homes that vanished or stayed idle for a day, at most once
// an hour. The process scan must be complete and the hub inventory must have been handed over; disk checks run
// outside r.mu, and every candidate is checked again under r.mu before any remote or cached state is removed.
func (n *Registry) pruneStaleCodexHomes(now time.Time, complete bool, beforeRelock func()) bool {
	r := n
	if r == nil || !complete {
		return false
	}
	r.mu.Lock()
	if !r.handed || now.Sub(r.lastHomePrune) < time.Hour {
		r.mu.Unlock()
		return false
	}
	r.lastHomePrune = now
	discovered, live, configured := slices.Collect(maps.Keys(r.autoHomes)), maps.Clone(r.liveHomeProcs), maps.Clone(r.configuredHomes)
	legacy := r.config.LegacyHome
	r.mu.Unlock()
	def := canonicalCodexHome(n.defaultHome(), n.home)
	envHome := ""
	if n.root == "" {
		envHome = canonicalCodexHome(os.Getenv("CODEX_HOME"), n.home)
	}
	stale := codexhome.StaleDiscoveredHomes(discovered, live, configured, def, legacy, now)
	if len(stale) == 0 {
		return false
	}
	if hook := beforeRelock; hook != nil {
		hook()
	}
	r.mu.Lock()
	stale = slices.DeleteFunc(stale, func(h string) bool {
		return r.liveHomeProcs[h] > 0 || r.configuredHomes[h] || !r.autoHomes[h] || h == envHome ||
			codexhome.IsDefaultHome(h, def, r.config.LegacyHome)
	})
	if len(stale) == 0 {
		r.mu.Unlock()
		return false
	}
	homes, closed := n.removeHomesLocked(func(h string) bool { return slices.Contains(stale, h) })
	for _, h := range stale {
		delete(r.autoHomes, h)
	}
	r.foundHomes = slices.DeleteFunc(r.foundHomes, func(h string) bool { return slices.Contains(stale, h) })
	r.mu.Unlock()
	n.finishCodexHomeRemoval(homes, closed, true, false)
	return true
}

func (n *Registry) Run(ctx context.Context, ready <-chan struct{}, configWait time.Duration, notify func()) {
	select {
	case <-ready:
	case <-time.After(configWait):
	case <-ctx.Done():
		return
	}
	n.Configure(proto.CodexConfig{})
	go n.publish(ctx, notify)
	n.Remember()
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	scanAt := time.Time{}
	var hookHomes []string
	for {
		// Also scan right after the Claude scan took a newer process snapshot, so both share one walk of /proc.
		if time.Since(scanAt) >= 30*time.Second || hostproc.ProcSnapshotAfter(scanAt) {
			n.Discover()
			scanAt = time.Now()
			n.hooks.PruneCodexHooks(scanAt)
		}
		cfg := n.Inventory()
		activeHomes := slices.DeleteFunc(slices.Clone(cfg.Homes), func(h string) bool {
			return n.DirBlocked(h, nil) || n.TemporaryHome(h)
		})
		if !slices.Equal(hookHomes, activeHomes) {
			n.hooks.EnsureCodexHooks(activeHomes)
			hookHomes = activeHomes
		}
		deadline := time.Now().Add(n.homes.CodexHomeListBudget())
		for _, home := range activeHomes {
			n.homes.IndexCodexHome(home, deadline)
		}
		activeServers := slices.DeleteFunc(slices.Clone(cfg.Servers), func(s proto.CodexServer) bool {
			return n.DirBlocked(s.Home, nil) || n.TemporaryHome(s.Home)
		})
		n.AttachServers(ctx, activeServers) // but not to the ones a runtime claims (codex_instance_claims.go)
		select {
		case <-ctx.Done():
			for _, c := range n.Remotes() {
				c.close()
			}
			return
		case <-tick.C:
		case <-n.reconnect:
			scanAt = time.Time{}
		}
	}
}

func (n *Registry) publish(ctx context.Context, notify func()) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-n.kick:
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		for len(n.kick) > 0 {
			<-n.kick
		}
		notify()
	}
}

type Hooks interface {
	PruneCodexHooks(time.Time)
	EnsureCodexHooks([]string)
}
type HomeIndex interface {
	CodexHomeListBudget() time.Duration
	CodexHomeReadable(string, time.Time) bool
	IndexCodexHome(string, time.Time) bool
}
type DiscoveryFacts interface {
	ProbeDir(string) bool
	SessionBlocked(string) bool
	ObservedPane(string, string) string
	ProcessStart(int) string
	OtherTranscripts() []string
	KeepThread(string, string) bool
}
type ProcessTable interface {
	Processes() ([]codexdiscovery.Process, bool)
}

func (r *Registry) Scan() ([]codexdiscovery.Process, bool) {
	if r.table != nil {
		return r.table.Processes()
	}
	return codexdiscovery.Scan()
}
func (r *Registry) WriterStatus(pass *codexhome.WriterSnapshot) (bool, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return pass != nil && pass.ReplacedBy(r.writers), r.writers.Incomplete(r.writerScan, pass)
}
func (r *Registry) QuitBlocked(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	can, tracked := r.liveCanQuit[id]
	return tracked && !can
}
func (r *Registry) StdioRunning(home string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stdioHomes[home]
}
