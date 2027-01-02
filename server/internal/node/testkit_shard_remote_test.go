package node

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/codexdriver"
)

// Universal remote helpers for every node compile shard. Mechanically split from the former
// monolithic testkit_node_shard_test.go (Refs #33387); helpers only, no Test/Benchmark/Fuzz/Example.

const remoteRaw = "11111111-2222-3333-4444-555555555555"

const remoteOther = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"

func remoteTestNode(t *testing.T) *Node {
	n, home := testNode(t)
	resetCodexPool(n)
	setProcesses(n, func() []codexdiscovery.Process { return nil })

	fixtureCodexIndex(n)
	n.logger.SetOutput(io.Discard)
	n.transcriptMetaCache.ClearMetaAndScans()
	n.dir = filepath.Join(home, ".persona")
	n.codexPool.Configure(proto.CodexConfig{})
	return n
}

func connectRemoteFixture(t *testing.T, n *Node, home, id string, threads ...string) (*codexdriver.Server, *codexdaemon.Remote) {
	t.Helper()
	f := &codexdriver.Server{Home: home, Threads: threads}
	server := httptest.NewServer(http.HandlerFunc(f.Serve))
	t.Cleanup(server.Close)
	c := connectFixtureEndpoint(t, n, home, id, "ws"+strings.TrimPrefix(server.URL, "http"))
	return f, c
}

func remoteAssistantTestNode(t *testing.T) *Node {
	t.Helper()
	n := remoteTestNode(t)
	if _, err := request(t, n, "node.configure", map[string]any{"machine_id": "box", "manager_id": "assistant"}); err != nil {
		t.Fatal(err)
	}
	return n
}

func writeOfflineAssistantHeader(t *testing.T, base, raw, cwd string, data map[string]any) string {
	t.Helper()
	now := time.Now()
	writeRollout(t, base, raw, cwd, now, now)
	path := codexhistory.RolloutPath(filepath.Join(base, ".codex"), raw)
	writeOfflineAssistantHeaderAt(t, path, raw, cwd, data)
	return path
}

func writeOfflineAssistantHeaderAt(t *testing.T, path, raw, cwd string, data map[string]any) {
	t.Helper()
	payload := map[string]any{"id": raw, "cwd": cwd, "originator": codexAssistantClient}
	for key, value := range data {
		payload[key] = value
	}
	header, err := json.Marshal(map[string]any{"type": "session_meta", "payload": payload})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(header, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

// daemonPane is a node with a live Codex pane whose thread (remoteRaw) a connected app-server runs.
func daemonPane(t *testing.T) (*Node, *codexdriver.Server, *codexdaemon.Remote, *fakeHub) {
	t.Helper()
	n := remoteTestNode(t)
	fh := withFakeHub(t, n)
	home := canonicalCodexHome(filepath.Join(n.home, ".codex"), n.home) // the default home: thread ids stay as they are
	f, c := connectRemoteFixture(t, n, home, "daemon", remoteRaw)
	if id := n.codexPool.Register(home, remoteRaw, ""); id != remoteRaw {
		t.Fatalf("registered as %q", id)
	}
	seedLiveAgent(n, remoteRaw, host.Agent{Agent: "codex", PaneID: "w1:p1", Cwd: home, AgentStatus: proto.StatusIdle})
	return n, f, c, fh
}

type checkedProcesses func() ([]codexdiscovery.Process, bool)

func (p checkedProcesses) Processes() ([]codexdiscovery.Process, bool) { return p() }

func setProcesses(n *Node, scan func() []codexdiscovery.Process) {
	setCheckedProcesses(n, func() ([]codexdiscovery.Process, bool) { return scan(), true })
}
func setCheckedProcesses(n *Node, scan checkedProcesses) {
	if n.codexPool == nil {
		resetCodexPool(n)
	}
	n.codexTable = scan
	n.codexPool.Discovery(scan, n, n, n, n.hookDriver(), n, n.codexPool.Index())
}
func resetCodexPool(n *Node) {
	n.codexPool = codexdaemon.NewRegistry()
	n.codexPool.AllowTemporaryHomes(true)
	n.bindCodex()
}
func fixtureIndex(n *Node, index *codexhome.HomeIndex) {
	n.codexPool.Discovery(n.codexTable, n, n, n, n.hookDriver(), n, index)
}
func fixtureRemote(n *Node, id string) *codexdaemon.Remote { return fixtureRemotes(n)[id] }
func fixtureRemotes(n *Node) map[string]*codexdaemon.Remote {
	servers, _ := n.codexPool.Connections()
	return servers
}
func fixtureSource(r *codexdaemon.Registry, id string, src codexdaemon.Source) {
	if src.Thread() == id && r.LegacyHome() != src.Home() {
		r.Configure(proto.CodexConfig{LegacyHome: src.Home()})
	}
	r.RegisterCanonical(src.Home(), src.Thread(), src.Path())
}

type fixtureDiscovery struct {
	*Node
	process codexdiscovery.Process
	paths   []string
	start   string
}

func (d fixtureDiscovery) OpenFiles([]codexdiscovery.Process) (map[int][]string, bool) {
	return map[int][]string{d.process.PID: d.paths}, true
}
func (d fixtureDiscovery) ObservedPane(pane, _ string) string { return pane }
func (d fixtureDiscovery) ProcessStart(int) string            { return d.start }
func (d fixtureDiscovery) DaemonCLI() string                  { return "" }
func (d fixtureDiscovery) Processes() ([]codexdiscovery.Process, bool) {
	return []codexdiscovery.Process{d.process}, true
}
func (d fixtureDiscovery) discover() {
	r := d.codexPool
	r.Discovery(d, d, d, d.Node, d.Node.hookDriver(), d.Node, r.Index())
	r.Discover()
}
func fixturePaneProcess(n *Node, home, pane string, pid int, start string) {
	fixtureDiscovery{Node: n, start: start, process: codexdiscovery.Process{Home: home, Pane: pane, PID: pid}}.discover()
}

func fixtureHolder(n *Node, id, holder string) {
	if holder == "" {
		setProcesses(n, func() []codexdiscovery.Process { return nil })
		n.codexPool.Discover()
		return
	}
	src, ok := n.codexPool.Source(id)
	if !ok {
		src = codexdaemon.NewSource(n.codexHome(), id, "")
	}
	if src.Path() == "" {
		src = src.WithPath(codexhistory.RolloutPath(src.Home(), src.Thread()))
	}
	if src.Path() == "" {
		src = src.WithPath(filepath.Join(src.Home(), "sessions", "2026", "01", "01", "rollout-2026-01-01T00-00-00-"+src.Thread()+".jsonl"))
	}
	proc := codexdiscovery.Process{Home: src.Home(), PID: 123}
	if holder == "app-server" {
		proc.Endpoint = "stdio"
	}
	fixtureDiscovery{Node: n, process: proc, paths: []string{src.Path()}}.discover()
}
func fixtureList(n *Node, row proto.Session) {
	r := n.codexPool
	rows, _, _, _, _, _ := r.ListSnapshot(r.Inventory())
	if rows == nil {
		rows = map[string]proto.Session{}
	}
	rows[row.SessionID] = row
	r.PublishList(r.BeginList(), nil, codexask.ArchiveCheck{}, nil, nil, nil, rows, r.QuestionSources(""))
}
func fixtureOwner(t *testing.T, n *Node, home, server, thread string, join bool) *codexdaemon.Remote {
	t.Helper()
	_, c := connectRemoteFixture(t, n, home, server, thread)
	if join {
		if err := c.Join(t.Context(), c.LoadedThreads()[thread].PublicID(), true); err != nil {
			t.Fatal(err)
		}
	}
	return c
}
func fixtureLoaded(t *testing.T, n *Node, home, server, thread string, details map[string]any) *codexdaemon.Remote {
	t.Helper()
	details["id"] = thread
	if details["cwd"] == nil {
		details["cwd"] = n.home
	}
	if details["status"] == nil {
		details["status"] = map[string]string{"type": "idle"}
	}
	f := &codexdriver.Server{Home: home, Threads: []string{thread}, Response: func(m string, _ map[string]any) (any, bool) {
		return map[string]any{"thread": details}, m == "thread/read" || m == "thread/resume"
	}}
	serverHTTP := httptest.NewServer(http.HandlerFunc(f.Serve))
	t.Cleanup(serverHTTP.Close)
	return connectFixtureEndpoint(t, n, home, server, "ws"+strings.TrimPrefix(serverHTTP.URL, "http"))
}
func preparedOwner(t *testing.T, n *Node, p *codexdaemon.PreparedThread) *codexdaemon.Remote {
	t.Helper()
	c, _, err := n.codexPool.Owner(p.Public())
	if err != nil {
		t.Fatal(err)
	}
	return c
}
