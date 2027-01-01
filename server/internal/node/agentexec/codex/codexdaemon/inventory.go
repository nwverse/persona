package codexdaemon

import (
	"cmp"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/localpath"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Registry) Configure(c proto.CodexConfig) {
	if n == nil {
		return
	}
	if n.root != "" {
		discovery := false
		c = proto.CodexConfig{Homes: []string{n.root}, LegacyHome: n.root, Discovery: &discovery}
	}
	// Resolve aliases before publishing this inventory. Neither a slow mount nor
	// a control socket probe may block readers of the registry.
	servers := codexhome.CanonicalServers(c.Servers, n.home, func(p string) string { return localpath.ResolveExisting(p, filepath.EvalSymlinks) })
	homes := append(slices.Clone(c.Homes), n.defaultHome(), c.LegacyHome)
	if n.root == "" {
		homes = append(homes, os.Getenv("CODEX_HOME"))
	}
	canonical := make(map[string]string, len(homes)+len(c.AutoHomes))
	for _, raw := range homes {
		canonical[raw] = canonicalCodexHome(raw, n.home)
	}
	for _, raw := range c.AutoHomes {
		canonical[raw] = canonicalCodexHome(raw, n.home)
	}
	r := n
	r.mu.Lock()
	for _, id := range c.BlockedIDs {
		if nodeclient.ValidSessionID(id) && !slices.Contains(r.config.BlockedIDs, id) {
			r.config.BlockedIDs = append(r.config.BlockedIDs, id)
		}
	}
	if r.writers.ConfigureDiscovery(&r.writerScan, &r.config, c.Discovery, r.liveEndpoints, r.liveCanQuit) {
		r.byPane, r.byPanePID, r.byPanePIDStart = nil, nil, nil
	}
	if c.LegacyHome != "" && len(r.threads) == 0 {
		r.config.LegacyHome = canonical[c.LegacyHome]
		r.appThreadsGen = nil
	}
	if r.config.LegacyHome == "" {
		r.config.LegacyHome = canonical[cmp.Or(c.LegacyHome, n.defaultHome())]
		r.appThreadsGen = nil
	}
	explicitHomes := len(c.Homes)
	echo := codexhome.RestoreDiscovered(r.configuredHomes, r.autoHomes, r.handed, c.AutoHomes, func(h string) string { return canonical[h] })
	for i, home := range homes {
		p := canonical[home]
		if p == "" || n.dirBlockedLocked(p) || n.TemporaryHome(p) {
			continue
		}
		if i >= explicitHomes || !echo(home, p) {
			codexhome.ProtectHome(r.configuredHomes, r.autoHomes, p)
		}
		if !slices.Contains(r.config.Homes, p) {
			r.config.Homes = append(r.config.Homes, p)
		}
	}
	r.config.Homes = slices.DeleteFunc(r.config.Homes, func(h string) bool {
		return n.dirBlockedLocked(h) || n.TemporaryHome(h)
	})
	for idx, s := range servers {
		raw := c.Servers[idx].Home
		if s.ID == "" || s.Home == "" || s.Endpoint == "" || n.dirBlockedLocked(s.Home) || n.TemporaryHome(s.Home) {
			continue
		}
		if !strings.HasPrefix(s.ID, "discovered-") || !echo(raw, s.Home) {
			codexhome.ProtectHome(r.configuredHomes, r.autoHomes, s.Home)
		}
		codexhome.RegisterServer(&r.config, s)
	}
	r.config.Servers = slices.DeleteFunc(r.config.Servers, func(s proto.CodexServer) bool {
		return n.dirBlockedLocked(s.Home) || n.TemporaryHome(s.Home)
	})
	if r.config.Joined == nil {
		r.config.Joined = map[string]string{}
	}
	for id, instance := range c.Joined {
		if nodeclient.ValidSessionID(id) && (r.exits == nil || !r.exits.IsExited(id)) {
			r.config.Joined[id] = instance
		}
	}
	var retired []*Remote
	for _, id := range codexhome.MergeControlServers(&r.config) {
		r.retryBook.Forget(id)
		if remote := r.remotes[id]; remote != nil {
			remote.queues.Retire()
			delete(r.remotes, id)
			retired = append(retired, remote)
		}
	}
	configuredHomes := slices.Clone(r.config.Homes)
	r.mu.Unlock()
	r.noteExternalHomes(configuredHomes)
	for _, remote := range retired {
		remote.close()
	}
}

func (n *Registry) Inventory() proto.CodexConfig {
	if n == nil {
		return proto.CodexConfig{}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return codexhome.CloneConfig(n.config)
}

// rememberCodex reports the inventory for the hub to keep, once the hub handed this connection what it kept
// (codexHanded); before that it only notes that a report waits.
func (n *Registry) Remember() {
	r := n
	r.reportMu.Lock()
	defer r.reportMu.Unlock()
	r.mu.Lock()
	if !r.handed {
		r.held = true
		r.mu.Unlock()
		return
	}
	cfg, report := codexhome.CloneConfig(r.config), r.publisher
	cfg.AutoHomes = codexhome.DiscoveredIn(cfg.Homes, r.autoHomes)
	r.mu.Unlock()
	if report != nil {
		_ = report.Notify("codex.inventory", cfg)
	}
}

// codexHanded: node.configure handed the inventory the hub keeps (configureCodex merged it). A report that waited for
// it goes now, with what the node found meanwhile added to the hub's.
func (n *Registry) Handed() {
	r := n
	r.mu.Lock()
	held := r.held && !r.handed
	r.handed, r.held = true, false
	r.mu.Unlock()
	if held {
		n.Remember()
	}
}

func (n *Registry) Notify() {
	if n == nil {
		return
	}
	select {
	case n.kick <- struct{}{}:
	default:
	}
}

type TranscriptScope interface {
	AllowsTranscript(string) bool
	SameHome(string) bool
}

func canonicalIn(home, base string, resolve func(string) string) string {
	if resolve == nil {
		resolve = func(p string) string { return localpath.ResolveExisting(p, filepath.EvalSymlinks) }
	}
	return codexhome.CanonicalHome(home, base, resolve)
}
func canonicalCodexHome(home, base string) string { return canonicalIn(home, base, nil) }
func (r *Registry) defaultHome() string {
	if r.root != "" {
		return r.root
	}
	return filepath.Join(r.home, ".codex")
}
