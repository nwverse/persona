package codexdaemon

import (
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/testkit/codexdriver"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testhome"
)

type socketFixture struct {
	*Registry
	home   string
	server *codexdriver.Server
}

func socketRegistry(t *testing.T) socketFixture {
	t.Helper()
	home := socketHome(t)
	return socketFixture{remoteTestNode(t), home, &codexdriver.Server{Home: home, Threads: []string{remoteRaw}}}
}
func (r socketFixture) remote(id string) *Remote {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.remotes[id]
}
func (r socketFixture) ready(id, endpoint string) bool {
	c := r.readyStartRemote(r.home, endpoint)
	return c != nil && c.spec.ID == id
}

func listen(t *testing.T, socket string) net.Listener {
	t.Helper()
	ln, err := osproc.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	if runtime.GOOS != "windows" {
		if err := os.Chmod(socket, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return ln
}

func serveSocket(t *testing.T, socket string, handler http.HandlerFunc) {
	t.Helper()
	ln := listen(t, socket)
	server := &http.Server{Handler: handler}
	go server.Serve(ln)
	t.Cleanup(func() { server.Close() })
}

func socketHome(t *testing.T) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(testhome.ShortTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	return home
}

// linkHome creates a second spelling of a temporary Codex home.
func linkHome(t *testing.T, home string) string {
	t.Helper()
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(testhome.ShortTempDir(t), "linked")
	if err := os.Symlink(home, alias); err != nil {
		t.Fatal(err)
	}
	return alias
}

func (r socketFixture) controlSocket(t *testing.T) (string, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Unix home symlink fixture")
	}
	alias := linkHome(t, r.home)
	endpoint := codexhome.ControlEndpoint(r.home)
	socket := strings.TrimPrefix(endpoint, "unix://")
	if err := os.Mkdir(filepath.Dir(socket), 0o700); err != nil {
		t.Fatal(err)
	}
	serveSocket(t, socket, r.server.Serve)
	return alias, endpoint
}

func TestCodexRegistryControlSocketAlias(t *testing.T) {
	r := socketRegistry(t)
	alias, endpoint := r.controlSocket(t)
	saved := proto.CodexServer{ID: "work", Name: "Work", Home: alias, Endpoint: codexhome.ControlEndpoint(alias)}
	id := r.Register(r.home, remoteRaw, "")
	cfg := proto.CodexConfig{Servers: []proto.CodexServer{saved}, Joined: map[string]string{id: saved.ID}}
	for range 2 {
		r.Configure(cfg)
		r.Discover()
		got := r.Inventory()
		r.AttachServers(t.Context(), got.Servers)
		waitFor(t, "all registered connections initialized", func() bool { return r.server.Count("initialize") >= len(got.Servers) })
		if open, accepted := r.server.Conns(); open != 1 || accepted != 1 {
			t.Fatalf("one control socket has %d open connections, %d accepted, %d registry entries", open, accepted, len(got.Servers))
		}
		want := proto.CodexServer{ID: saved.ID, Name: saved.Name, Home: r.home, Endpoint: endpoint}
		if !slices.Equal(got.Servers, []proto.CodexServer{want}) || got.Joined[id] != saved.ID {
			t.Fatalf("servers = %+v, joined = %v", got.Servers, got.Joined)
		}
	}
	waitFor(t, "one owner on the control route", func() bool {
		owner, thread, err := r.Owner(id)
		return err == nil && thread.joined && owner == r.readyStartRemote(r.home, endpoint)
	})
	r.remote(saved.ID).close()
}

func TestCodexRegistryLateControlAlias(t *testing.T) {
	r := socketRegistry(t)
	alias, endpoint := r.controlSocket(t)
	r.Configure(proto.CodexConfig{Homes: []string{r.home}})
	r.Discover()
	before := r.Inventory().Servers
	if len(before) != 1 {
		t.Fatalf("discovered servers = %+v", before)
	}
	r.AttachServers(t.Context(), before)
	waitFor(t, "discovered route ready", func() bool { return r.ready(before[0].ID, endpoint) })
	old := r.remote(before[0].ID).done
	named := proto.CodexServer{ID: "work", Home: r.home, Endpoint: codexhome.ControlEndpoint(alias)}
	r.Configure(proto.CodexConfig{Servers: []proto.CodexServer{named}})
	select {
	case <-old:
	default:
		t.Fatal("superseded discovery still connected")
	}
	r.AttachServers(t.Context(), before) // a stale snapshot must not reattach the retired ID
	if r.remote(before[0].ID) != nil {
		t.Fatal("stale inventory reopened the discovered route")
	}
	r.AttachServers(t.Context(), r.Inventory().Servers)
	waitFor(t, "named route ready", func() bool { return r.ready(named.ID, endpoint) })
	r.remote(named.ID).close()
}

func TestCodexRegistrySocketBoundaries(t *testing.T) {
	r := socketRegistry(t)
	const historyThread = "50923456-1000-4000-8000-000000000001"
	const otherThread = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	alias, endpoint := r.controlSocket(t)
	home := r.home
	socket := strings.TrimPrefix(endpoint, "unix://")
	other := filepath.Join(home, "other.sock")
	listen(t, other)
	untrusted := filepath.Join(home, "untrusted.sock")
	if err := os.Symlink(socket, untrusted); err != nil {
		t.Fatal(err)
	}
	otherHome := socketHome(t)
	r.Configure(proto.CodexConfig{Servers: []proto.CodexServer{
		{ID: "different-home", Home: otherHome, Endpoint: endpoint},
		{ID: "different-socket", Home: home, Endpoint: "unix://" + other},
		{ID: "untrusted", Home: home, Endpoint: "unix://" + untrusted},
	}})
	r.Configure(proto.CodexConfig{Homes: []string{home}})
	r.Discover()
	got := r.Inventory()
	if len(got.Servers) != 4 || got.Servers[3].Home != home || got.Servers[3].Endpoint != endpoint {
		t.Fatalf("expected one additional control route for this home, got %+v", got.Servers)
	}
	if _, _, err := ValidateEndpoint(got.Servers[2].Endpoint); err == nil {
		t.Fatal("registry bypassed socket symlink validation")
	}
	r.table = fixtureProcesses(func() ([]codexdiscovery.Process, bool) {
		return []codexdiscovery.Process{{Home: r.home, Endpoint: codexhome.ControlEndpoint(alias)}}, true
	})

	// The hub can return both an older discovery and a named server after local discovery ran.
	named := proto.CodexServer{ID: "work", Home: home, Endpoint: endpoint}
	previous := proto.CodexServer{ID: "discovered-old", Home: home, Endpoint: codexhome.ControlEndpoint(alias)}
	cfg := proto.CodexConfig{Servers: []proto.CodexServer{previous, named},
		Joined: map[string]string{historyThread: previous.ID, otherThread: got.Servers[3].ID}}
	for range 2 {
		r.Configure(cfg)
		r.Discover()
		got = r.Inventory()
		if len(got.Servers) != 4 || got.Servers[3] != named || got.Joined[historyThread] != named.ID || got.Joined[otherThread] != named.ID {
			t.Fatalf("servers = %+v, joined = %v", got.Servers, got.Joined)
		}
	}
	second := proto.CodexServer{ID: "second", Home: home, Endpoint: codexhome.ControlEndpoint(alias)}
	r.Configure(proto.CodexConfig{Servers: []proto.CodexServer{second}, Joined: map[string]string{otherThread: second.ID}})
	got = r.Inventory()
	if len(got.Servers) != 5 || got.Joined[historyThread] != named.ID || got.Joined[otherThread] != second.ID {
		t.Fatal("combined two explicit instance IDs or moved their joins")
	}
}

func TestCodexRemotePrivateUnixWebSocket(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f := &codexdriver.Server{Home: home, Threads: []string{remoteRaw}}
	// A Unix socket path must fit sun_path (104 bytes on macOS); TempDir under /var/folders with this test's name does not.
	// Use a private temporary directory on Windows too.
	dir := privateTestHome(t)
	socket := filepath.Join(dir, "server.sock")
	serveSocket(t, socket, f.Serve)
	connectFixtureEndpoint(t, n, home, "unix", "unix://"+socket)
	waitFor(t, "Unix WebSocket handshake", func() bool { _, _, err := n.Owner(n.Register(home, remoteRaw, "")); return err == nil })
	if f.Count("initialize") != 1 || f.Count("thread/resume") != 0 {
		t.Fatal("Unix transport did not initialize exactly once")
	}
	// Windows has no mode bits: PrivateSocket reads the access list there, which chmod leaves.
	if runtime.GOOS != "windows" {
		_ = os.Chmod(socket, 0666)
		if _, _, err := ValidateEndpoint("unix://" + socket); err == nil {
			t.Fatal("accepted insecure socket")
		}
	}
	for _, endpoint := range []string{"ws://example.com:80", "ws://127.0.0.1:80/?token=secret", "ws://user:pass@127.0.0.1:80"} {
		if _, _, err := ValidateEndpoint(endpoint); err == nil {
			t.Fatalf("accepted unsafe endpoint %q", endpoint)
		}
	}
}

func TestCodexDiscoverySpacesAliasesAndRememberedHomes(t *testing.T) {
	n := remoteTestNode(t)
	home := filepath.Join(t.TempDir(), "profile with spaces")
	alias := linkHome(t, home)
	p, ok := codexdiscovery.ParseArgs(123, []string{"/Applications/Sample App.app/bin/codex", "app-server"}, "CODEX_HOME="+home+" OTHER_VAR=x")
	if !ok || p.Home != home {
		t.Fatalf("profile parse: %+v", p)
	}
	p.PID = 0
	n.table = fixtureProcesses(func() ([]codexdiscovery.Process, bool) { return []codexdiscovery.Process{p, {Home: alias}}, true })
	n.Discover()
	cfg := n.Inventory()
	if len(cfg.Homes) != 2 {
		t.Fatalf("aliases not deduplicated: %v", cfg.Homes)
	}
	n2 := remoteTestNode(t)
	n2.Configure(cfg)
	if n.Register(home, remoteRaw, "") != n2.Register(home, remoteRaw, "") {
		t.Fatal("restart changed identity")
	}
}
