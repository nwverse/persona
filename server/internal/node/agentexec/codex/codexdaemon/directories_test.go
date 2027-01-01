package codexdaemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexcache"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testhome"
)

func newPruneTestNode(t *testing.T) *Registry {
	n := remoteTestNode(t)
	n.allowTempCodexHomes = false

	n.liveHomeProcs = map[string]int{}
	n.handed = true
	return n
}

func TestCodexTemporaryHomeScopeAndConfigure(t *testing.T) {
	n := newPruneTestNode(t)
	home := filepath.Join(os.TempDir(), "fixture", ".codex")
	testhome.RequireTrue(t, n.TemporaryHome(home), "temporary home was not filtered")
	n.root = home
	testhome.RequireFalse(t, n.TemporaryHome(home), "a scoped session home must be exempt")
	n.root, n.allowTempCodexHomes = "", true
	testhome.RequireFalse(t, n.TemporaryHome(home), "the per-node fixture switch did not allow the home")
	n.allowTempCodexHomes = false
	n.Configure(proto.CodexConfig{Homes: []string{home}})
	testhome.RequireNotContains(t, n.Inventory().Homes, canonicalCodexHome(home, n.home))
}

func TestConfigureCodexPromotesDiscoveredHomesAtTheRightTime(t *testing.T) {
	n := newPruneTestNode(t)
	n.allowTempCodexHomes = true
	r := n
	r.handed = false
	old := time.Now().Add(-30 * time.Hour)
	root := t.TempDir()
	auto := testhome.OldDir(t, root, "auto", old)
	explicit := testhome.OldDir(t, root, "explicit", old)
	r.autoHomes[auto] = true
	n.Configure(proto.CodexConfig{Homes: []string{auto, explicit}})
	testhome.RequireMapKey(t, r.configuredHomes, auto)
	testhome.RequireNoMapKey(t, r.autoHomes, auto)
	r.handed = true
	echoed := testhome.OldDir(t, root, "echoed", old)
	r.autoHomes[echoed] = true
	discoveredServer := testhome.OldDir(t, root, "discovered-server", old)
	r.autoHomes[discoveredServer] = true
	n.Configure(proto.CodexConfig{
		Homes:   []string{echoed},
		Servers: []proto.CodexServer{{ID: "discovered-one", Home: discoveredServer, Endpoint: "unix://discovered"}},
	})
	testhome.RequireMapKey(t, r.autoHomes, echoed)
	testhome.RequireMapKey(t, r.autoHomes, discoveredServer)
}

// Each connection starts an empty registry and gets the inventory back from the hub. A home discovery added is still
// retired there once idle; one the user configured, or whose origin the hub does not say, is not.
func TestReconnectedNodeRetiresOnlyDiscoveredHomes(t *testing.T) {
	root, old, kept, first := t.TempDir(), time.Now().Add(-30*time.Hour), []byte(nil), newPruneTestNode(t)
	auto, explicit := testhome.OldDir(t, root, "auto", old), testhome.OldDir(t, root, "explicit", old)
	first.allowTempCodexHomes = true
	first.table = fixtureProcesses(func() ([]codexdiscovery.Process, bool) {
		return []codexdiscovery.Process{{Home: auto}, {Home: explicit}}, true
	})
	first.publisher = reportFunc(func(c proto.CodexConfig) { kept, _ = json.Marshal(c) })
	first.Configure(proto.CodexConfig{Homes: []string{explicit}})
	first.Discover()
	for _, unmarked := range []bool{false, true} {
		var handed proto.CodexConfig
		if err := json.Unmarshal(kept, &handed); err != nil || !slices.Contains(handed.Homes, auto) {
			t.Fatalf("reported inventory %s: %v", kept, err)
		}
		if unmarked { // through a hub from before the field
			handed = proto.CodexConfig{Homes: handed.Homes, LegacyHome: handed.LegacyHome}
		}
		n := newPruneTestNode(t)
		n.allowTempCodexHomes, n.handed = true, false
		n.Configure(handed)
		n.Handed()
		n.pruneStaleCodexHomes(time.Now(), true, nil)
		if homes := n.Inventory().Homes; slices.Contains(homes, auto) != unmarked || !slices.Contains(homes, explicit) {
			t.Fatalf("unmarked %t: homes after the prune = %v", unmarked, homes)
		}
	}
}

func TestPruneStaleCodexHomesProtectsDefaultLegacyEnvAndServers(t *testing.T) {
	n := newPruneTestNode(t)
	n.allowTempCodexHomes = true
	r := n
	old := time.Now().Add(-30 * time.Hour)
	root := t.TempDir()
	legacy := testhome.OldDir(t, root, "legacy", old)
	server := testhome.OldDir(t, root, "server", old)
	envHome := filepath.Join(root, "env-missing")
	t.Setenv("CODEX_HOME", envHome)
	n.Configure(proto.CodexConfig{
		LegacyHome: legacy,
		Servers:    []proto.CodexServer{{ID: "explicit-server", Home: server, Endpoint: "unix://explicit"}},
	})
	homes := []string{n.defaultHome(), legacy, envHome, server}
	for _, home := range homes {
		r.autoHomes[canonicalCodexHome(home, n.home)] = true
	}
	testhome.RequireFalse(t, n.pruneStaleCodexHomes(time.Now(), true, nil), "a configured default, legacy, environment or server home was pruned")
	for _, home := range homes {
		testhome.RequireContains(t, r.config.Homes, canonicalCodexHome(home, n.home))
	}
}

func TestPruneStaleCodexHomesRequiresCompleteHandedScan(t *testing.T) {
	n := newPruneTestNode(t)
	r := n
	missing := filepath.Join(t.TempDir(), "missing")
	r.autoHomes[missing] = true
	r.config.Homes = []string{missing}
	r.handed = false
	testhome.RequireFalse(t, n.pruneStaleCodexHomes(time.Now(), true, nil), "prune ran before the hub inventory was handed over")
	r.handed = true
	testhome.RequireFalse(t, n.pruneStaleCodexHomes(time.Now(), false, nil), "prune ran on an incomplete process scan")
	testhome.RequireFalse(t, !n.pruneStaleCodexHomes(time.Now(), true, nil) || slices.Contains(r.config.Homes, missing), "a complete handed scan did not retire a missing discovered home")
}

func TestPruneStaleCodexHomesRechecksLiveBeforeRemoval(t *testing.T) {
	n := newPruneTestNode(t)
	r := n
	missing := filepath.Join(t.TempDir(), "missing")
	r.autoHomes[missing] = true
	r.config.Homes = []string{missing}
	beforeRelock := func() {
		r.mu.Lock()
		r.liveHomeProcs[missing] = 1
		r.mu.Unlock()
	}
	testhome.RequireFalse(t, n.pruneStaleCodexHomes(time.Now(), true, beforeRelock) || !slices.Contains(r.config.Homes, missing), "a home that became live during the scan was removed")
}

func TestPruneStaleCodexHomesClosesRemoteAndClearsState(t *testing.T) {
	n := newPruneTestNode(t)
	r := n
	missing := filepath.Join(t.TempDir(), "missing")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	r.remotes["srv"] = &Remote{pool: n, ctx: ctx, spec: proto.CodexServer{ID: "srv", Home: missing}, cancel: cancel, done: done}
	r.retryBook.Begin("srv", proto.CodexServer{ID: "srv"}, time.Now(), "p")
	r.daemonRestarts = map[string]time.Time{missing: time.Now()}
	r.autoHomes[missing], r.config.Homes = true, []string{missing}
	r.foundHomes = []string{missing}
	r.config.Servers = []proto.CodexServer{{ID: "srv", Home: missing, Endpoint: "unix://control"}}
	r.config.Joined = map[string]string{"thread": "srv"}
	id := "c0de-thread"
	r.threads[id] = Source{home: missing}
	r.lastRows = map[string]proto.Session{id: {}}
	r.appThreadsGen = map[string]appdb.Cursor{missing: {}}
	r.rolloutSnaps = map[string]Rollouts{missing: emptyRollouts{}}
	r.index = codexhome.NewHomeIndex(0, 0, 0)
	var codexNativeQueueCache codexcache.NativeCache
	r.native = &codexNativeQueueCache
	_, _, _, _, _ = codexNativeQueueCache.ReadDB(missing, filepath.Join(missing, "queue_1.sqlite"), time.Minute,
		func(string) string { return "stamp" }, func(context.Context, string, string, any) error { return nil })
	t.Cleanup(func() { codexNativeQueueCache.Delete(missing) })
	testhome.RequireTrue(t, n.pruneStaleCodexHomes(time.Now(), true, nil), "missing home was not pruned")
	testhome.RequireNoMapKey(t, r.remotes, "srv")
	if r.retryBook.Has("srv") {
		t.Fatal("retry book entry for srv should be gone")
	}
	testhome.RequireNoMapKey(t, r.daemonRestarts, missing)
	testhome.RequireNoMapKey(t, r.threads, id)
	testhome.RequireNoMapKey(t, r.lastRows, id)
	testhome.RequireNoMapKey(t, r.appThreadsGen, missing)
	testhome.RequireNoMapKey(t, r.rolloutSnaps, missing)
	testhome.RequireNoMapKey(t, r.autoHomes, missing)
	if r.index.KnownAbsent(missing) {
		t.Fatal("removed home still has fresh absent state")
	}
	testhome.RequireNotContains(t, r.foundHomes, missing)
	if len(r.config.Joined)+len(r.config.Homes)+len(r.config.Servers) != 0 || codexNativeQueueCache.Has(missing) {
		t.Fatal("inventory, joins or native queue cache still contain the pruned home")
	}
	select {
	case <-ctx.Done():
	default:
		t.Fatal("remote context was not cancelled")
	}
	select {
	case <-done:
	default:
		t.Fatal("remote connection was not closed")
	}
}

type emptyRollouts struct{}

func (emptyRollouts) EachRollout(func(string, string)) {}

type reportFunc func(proto.CodexConfig)

func (f reportFunc) Notify(_ string, v any) error { f(v.(proto.CodexConfig)); return nil }
