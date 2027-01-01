package companions

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	light "github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/runtimepkg"
)

// Pure OpenCode companion discovery, argv, and never-connected backoff tests live in
// server/internal/node/agentexec/light/{discovery_test.go,companion_test.go,supervisor_test.go}.
// The tests below cover supervision, plugin takeover and executable lookup.

func startOpencodeHello(t *testing.T, ctx context.Context, host *fixture, runtimeID, instance string) (net.Conn, <-chan error) {
	t.Helper()
	server, client := net.Pipe()
	t.Cleanup(func() { _ = client.Close() })
	go host.serve(ctx, server)
	peer := rpc.New("test", client)
	go peer.Serve(ctx, client)
	hello := make(chan error, 1)
	go func() {
		hello <- peer.Call(ctx, "runtime.hello", map[string]any{
			"runtime":  runtimeID,
			"agent":    "opencode",
			"name":     "opencode",
			"instance": instance,
		}, nil)
	}()
	return client, hello
}

func TestOpencodeBridgeDisabledSwitch(t *testing.T) {

	t.Setenv("PERSONA_BUILTIN_OPENCODE", "0")

	synctest.Test(t, func(t *testing.T) {
		started := make(chan struct{}, 1)
		host := newFixture(t, "runtime.sock")
		host.opencode.findBin = func() string { return "opencode" }
		host.opencode.command = func(context.Context, Run, string, string) (*exec.Cmd, error) {
			started <- struct{}{}
			return nil, errors.New("should not start")
		}

		host.opencode.enable(true)
		defer host.opencode.enable(false)
		synctest.Wait()
		select {
		case <-started:
			t.Fatal("started while PERSONA_BUILTIN_OPENCODE=0")
		default:
		}
	})
}

func TestOpencodeBridgeWakesOnExternalDisconnect(t *testing.T) {

	t.Setenv("PERSONA_BUILTIN_OPENCODE", "")

	synctest.Test(t, func(t *testing.T) {
		start := make(chan struct{}, 1)
		host := newFixture(t, "runtime.sock")
		host.opencode.findBin = func() string { return "opencode" }
		host.opencode.command = func(context.Context, Run, string, string) (*exec.Cmd, error) {
			start <- struct{}{}
			return nil, errors.New("test companion")
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		client, hello := startOpencodeHello(t, ctx, host, "opencode", "external")
		if err := <-hello; err != nil {
			t.Fatal(err)
		}
		host.opencode.enable(true)
		defer host.opencode.enable(false)
		synctest.Wait()
		select {
		case <-start:
			t.Fatal("started while external opencode companion was connected")
		default:
		}
		_ = client.Close()
		select {
		case <-start:
		case <-time.After(100 * time.Millisecond):
			t.Fatal("builtin opencode did not resume within 100ms of external disconnect")
		}
	})
}

func TestOpencodeBridgeYieldsToServePlugin(t *testing.T) {

	t.Setenv("PERSONA_BUILTIN_OPENCODE", "")

	synctest.Test(t, func(t *testing.T) {
		start := make(chan struct{}, 1)
		host := newFixture(t, "runtime.sock")
		host.opencode.findBin = func() string { return "opencode" }
		host.opencode.command = func(context.Context, Run, string, string) (*exec.Cmd, error) {
			start <- struct{}{}
			return nil, errors.New("test companion")
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		plugin, hello := startOpencodeHello(t, ctx, host, "opencode-4242", "opencode-4242")
		if err := <-hello; err != nil {
			t.Fatal(err)
		}
		host.opencode.enable(true)
		defer host.opencode.enable(false)
		synctest.Wait()
		select {
		case <-start:
			t.Fatal("started while active opencode serve plugin was connected")
		default:
		}
		_ = plugin.Close()
		select {
		case <-start:
		case <-time.After(100 * time.Millisecond):
			t.Fatal("builtin opencode did not resume within 100ms of plugin disconnect")
		}
	})
}

func TestOpencodeBridgeSupervisesAndYieldsToExternalAndPlugin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fixture")
	}
	dir := t.TempDir()
	marks := filepath.Join(dir, "starts")
	t.Setenv("PERSONA_BUILTIN_OPENCODE", "")
	var probes atomic.Int32
	n := newFixture(t, "runtime.sock")
	n.opencode.findBin = func() string {
		probes.Add(1)
		return "/opt/agent/bin/opencode"
	}
	instances := make(chan string, 4)
	n.opencode.command = func(ctx context.Context, rh Run, opencodeBin, instance string) (*exec.Cmd, error) {
		instances <- instance
		return markedUntilTerm(marks, opencodeBin), nil
	}

	n.opencode.opts = []light.CompanionOption{
		light.WithCompanionTimings(10*time.Millisecond, 0, 0, 10*time.Millisecond, 0, 0),
	}

	n.opencode.enable(true)
	defer n.opencode.enable(false)

	builtinInstance := <-instances
	waitFor(t, "built-in opencode companion started", func() bool { return len(starts(marks)) == 1 })
	if got := starts(marks); got[0] != "/opt/agent/bin/opencode" {
		t.Fatalf("unexpected opencode binary: %v", got)
	}

	// Register the built-in companion connection.
	builtinHello := map[string]any{}
	builtinHello["runtime"], builtinHello["agent"], builtinHello["launcher"], builtinHello["instance"] = "opencode", "opencode", "opencode", builtinInstance
	builtin := dialRuntime(t, n, builtinHello)
	defer builtin.conn.Close()

	// An active opencode serve plugin (`opencode-7777`) connects: built-in yields and stops cleanly.
	pluginHello := map[string]any{
		"runtime":  "opencode-7777",
		"agent":    "opencode",
		"name":     "opencode",
		"instance": "opencode-7777",
		"caps":     map[string]any{"send": true, "interrupt": true},
	}
	plugin := dialRuntime(t, n, pluginHello)
	waitWithin(t, time.Second, "built-in opencode companion yielded to plugin", func() bool {
		got := starts(marks)
		return len(got) == 2 && got[1] == "stopped"
	})
	// The yielded built-in runtime connection must be evicted so opencodeConnected does not misclassify it as external.
	waitWithin(t, time.Second, "yielded built-in opencode connection closed", func() bool {
		select {
		case <-builtin.peer.Done():
			return true
		default:
			return false
		}
	})

	// While plugin stays connected, built-in stays off.
	probesBefore := probes.Load()
	waitFor(t, "probed while opencode plugin connected", func() bool { return probes.Load() >= probesBefore+2 })
	if got := starts(marks); len(got) != 2 {
		t.Fatalf("built-in companion restarted while plugin connected: %v", got)
	}

	// Once plugin disconnects, built-in resumes.
	_ = plugin.conn.Close()
	waitFor(t, "built-in opencode companion resumed after plugin disconnect", func() bool { return len(starts(marks)) == 3 })
	n.opencode.enable(false)
	if got := starts(marks); len(got) != 4 || got[3] != "stopped" {
		t.Fatalf("resumed opencode companion was not stopped cleanly: %v", got)
	}
}

func TestOpencodeBridgeCommandExtractsAndPassesFlags(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fixture")
	}
	dir := t.TempDir()
	pkgRoot := filepath.Join(dir, "pkgs", opencodePackage)
	for rel, body := range map[string]string{
		"opencode/package.json":     `{"type":"module"}`,
		"opencode/index.js":         "export default {}\n",
		"opencode/companion.mjs":    "console.log('ok')\n",
		"opencode/lib/companion.js": "export {}\n",
		"runtime-sdk/package.json":  `{"type":"module"}`,
		"runtime-sdk/index.js":      "export {}\n",
	} {
		p := filepath.Join(pkgRoot, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fakeNode := filepath.Join(dir, "node-22")
	if err := os.WriteFile(fakeNode, []byte("#!/bin/sh\nprintf 22.19.0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(runtimepkg.OverrideEnv, filepath.Join(dir, "pkgs"))
	t.Setenv("PERSONA_NODEJS", fakeNode)

	sock := filepath.Join(dir, "state", "runtime.sock")
	rh := newFixture(t, sock)
	cmd, err := rh.opencode.command(context.Background(), rh.run, "/usr/local/bin/opencode", "builtin-opencode-1-1")
	if err != nil {
		t.Fatalf("opencodeBridgeCommand: %v", err)
	}
	wantPrefix := filepath.Join(dir, "state", "runtime-packages", opencodePackage) + string(filepath.Separator)
	if !strings.HasPrefix(cmd.Dir, wantPrefix) {
		t.Fatalf("cmd.Dir = %q, want prefix %q", cmd.Dir, wantPrefix)
	}
	if _, err := os.Stat(filepath.Join(cmd.Dir, "opencode", "companion.mjs")); err != nil {
		t.Fatalf("unpacked companion.mjs missing: %v", err)
	}
	for _, flag := range []string{"--socket", sock, "--bin", "/usr/local/bin/opencode", "--personad-bin", rh.opencode.program, "--no-update", "--parent-stdin", "--instance", "builtin-opencode-1-1"} {
		if !slices.Contains(cmd.Args, flag) {
			t.Fatalf("cmd.Args %v missing %q", cmd.Args, flag)
		}
	}
}

// fakeOpencodeClock replaces one host's restart loop clock without mutating package globals.
type fakeOpencodeClock struct {
	mu    sync.Mutex
	now   time.Time
	waits []time.Duration
}

func useFakeOpencodeClock(host *fixture) *fakeOpencodeClock {
	c := &fakeOpencodeClock{now: time.Unix(1_700_000_000, 0)}
	nowFn := func() time.Time {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.now
	}
	afterFn := func(d time.Duration) <-chan time.Time {
		c.mu.Lock()
		c.now = c.now.Add(d)
		c.waits = append(c.waits, d)
		fired := make(chan time.Time, 1)
		fired <- c.now
		c.mu.Unlock()
		return fired
	}

	host.opencode.opts = append(host.opencode.opts, light.WithCompanionClock(nowFn, afterFn))

	return c
}

func (c *fakeOpencodeClock) recorded() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.waits)
}

// A companion that reached runtime.sock and then exits is restarted as before: the wait never passes a minute and the
// never-connected line is not logged.
func TestOpencodeBridgeConnectedCompanionKeepsMinuteCap(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fixture")
	}
	host := newFixture(t, "runtime.sock")
	t.Setenv("PERSONA_BUILTIN_OPENCODE", "")
	host.opencode.findBin = func() string { return "opencode" }

	dir := t.TempDir()
	instances := make(chan string, 1)
	host.opencode.command = func(_ context.Context, _ Run, _, instance string) (*exec.Cmd, error) {
		instances <- instance
		// Runs until the test has said hello as this instance and left again, then exits 0.
		gate := filepath.Join(dir, instance)
		return exec.Command("/bin/sh", "-c", fmt.Sprintf("while [ ! -f %q ]; do sleep 0.01; done", gate)), nil
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	clock := useFakeOpencodeClock(host)
	logs := &lockedLog{}
	host.logger.SetOutput(logs)
	host.opencode.enable(true)
	defer host.opencode.enable(false)
	const runs = 9
	for range runs {
		var instance string
		select {
		case instance = <-instances:
		case <-time.After(10 * time.Second):
			t.Fatal("companion not started")
		}
		client, hello := startOpencodeHello(t, ctx, host, "opencode", instance)
		if err := <-hello; err != nil {
			t.Fatal(err)
		}
		_ = client.Close()
		waitFor(t, "companion connection gone", func() bool {
			return host.reg.ConnCount() == 0
		})
		if err := os.WriteFile(filepath.Join(dir, instance), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	host.opencode.enable(false)

	if strings.Contains(logs.String(), "without connecting") {
		t.Fatalf("a connected companion was logged as never connecting:\n%s", logs.String())
	}
	waits := clock.recorded()
	if len(waits) < runs-1 {
		t.Fatalf("only %d restarts: %v", len(waits), waits)
	}
	if last := waits[len(waits)-1]; last != time.Minute || slices.Max(waits) != time.Minute {
		t.Fatalf("connected companion's waits %v, want them capped at a minute", waits)
	}
}
