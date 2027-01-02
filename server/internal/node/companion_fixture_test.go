package node

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/bridgehub"
	"github.com/nwverse/persona/server/internal/node/resident/hosted"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/runtimehost/companions"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

const agyPackage = "persona-antigravity-runtime"
const testProbe = 10 * time.Millisecond

// Each simulated executable belongs to one test, including its hot successor.
type testAgyProgram struct {
	companionEnv
	find                func() string
	command             func(context.Context, companions.Run, string, string) (*exec.Cmd, error)
	probe, drain, grace time.Duration
	watch               agy.WatchHooks
	proxy               func(context.Context) string
}

func (p testAgyProgram) Executable() string { return p.find() }
func (p testAgyProgram) Command(ctx context.Context, r companions.Run, bin, instance string) (*exec.Cmd, error) {
	return p.command(ctx, r, bin, instance)
}
func (p testAgyProgram) SystemProxy(ctx context.Context, env []string) []string {
	if p.proxy != nil {
		return append(env, p.proxy(ctx))
	}
	return p.companionEnv.SystemProxy(ctx, env)
}

func (p testAgyProgram) settings() companions.AgySettings {
	return companions.NewAgySettings(p, p.probe, p.drain, p.grace, p.watch)
}
func (p testAgyProgram) host(version, data, path string) *RuntimeHost {
	rh := &RuntimeHost{version: version, dataDir: data, path: path}
	rh.initBridges(p, p.settings())
	return rh
}

func (p testAgyProgram) at(t testing.TB, path string) *RuntimeHost {
	dir := filepath.Dir(path)
	if path == "runtime.sock" {
		dir = shortTempDir(t)
	}
	return p.host("test", dir, path)
}

func (p testAgyProgram) node(t *testing.T) (*Node, *runtimeHub) {
	dir := shortTempDir(t)
	rh := p.host("test", dir, filepath.Join(dir, "h.sock"))
	ctx, cancel := context.WithCancel(t.Context())
	if err := listenTestRuntime(ctx, rh); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); rh.waitDone() })
	return runtimeNodeOn(t, rh)
}

func testProgram(rh *RuntimeHost) companions.AgyProgram {
	return companions.NewAgyProgram(companions.NewConfig(rh.dataDir, ownProgram(), userHome(), distroNodeDir, agentSystemDirs, rh.logger), companionEnv{})
}

func enableBridge(rh *RuntimeHost, name string, on bool) {
	rh.bridges.MustResolve(bridgehub.LocalKey(name)).Enable(on)
}
func enableAgy(rh *RuntimeHost, on bool) { enableBridge(rh, agyRuntimeID, on) }

// Stage an inherited process through the same pending snapshot and expectation
// path used before the new host takes the runner stream.
type pendingAgy struct {
	companionRunners
	entry sessionhost.Hosted
}

func (p pendingAgy) Pending() ([]sessionhost.Hosted, bool) {
	return []sessionhost.Hosted{p.entry}, true
}
func stageAgy(t testing.TB, rh *RuntimeHost, instance string, pid int, bin string) {
	stageProcess(t, rh, instance, pid, bin, "")
}

func stageProcess(t testing.TB, rh *RuntimeHost, instance string, pid int, bin, start string) {
	t.Helper()
	enableAgy(rh, false)
	if instance == "" {
		return
	}
	raw, err := (agy.CompanionState{Instance: instance, Socket: rh.path, AgyBin: bin}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	rh.mu.Lock()
	rh.runners = pendingAgy{companionRunners{hosted.NewRunners(rh.dataDir, runnerHandoverPossible)}, sessionhost.Hosted{Conv: "agyc-fixture", Runtime: agy.CompanionRuntime, AdapterBlob: raw, ChildPID: pid, ChildStart: start}}
	rh.mu.Unlock()
	enableAgy(rh, true)
	t.Cleanup(func() { enableAgy(rh, false) })
	if got := rh.companions.AgyStatus().Instance(); got != instance {
		t.Fatalf("expected inherited %q, got %q", instance, got)
	}
}

// agySupervised: the bridge has launched its companion and supervises it, so a stop now sends it a TERM. Its start
// mark comes earlier, mid-launch; a stop then abandons the launch, and the runner kills the companion outright.
func agySupervised(rh *RuntimeHost) bool {
	return rh.companions.AgyStatus().PID() > 0
}

func agyPeer(rh *RuntimeHost, instance string) *runtimeowner.Conn {
	if h := rh.reg.Runtime(agyRuntimeID); h != nil && h.Facts().Hello().Instance == instance {
		return h
	}
	return nil
}

func failedAgy(t *testing.T, reason string) *RuntimeHost {
	p := testAgyProgram{find: func() string { return "agy" }, command: func(context.Context, companions.Run, string, string) (*exec.Cmd, error) {
		return nil, errors.New(reason)
	}}
	rh := p.at(t, filepath.Join(t.TempDir(), "runtime.sock"))
	enableAgy(rh, true)
	t.Cleanup(func() { enableAgy(rh, false) })
	waitFor(t, "bridge launch failure", func() bool { return rh.companions.AgyFailure() != "" })
	return rh
}

// A live local Desktop descriptor makes automatic startup observable even
// before the settle delay elapses. Stopping must clear that observation.
func TestAgyDesktopBridgeEnableAutoCompanionsSwitch(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("desktop is disabled on this platform")
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	port := l.Addr().(*net.TCPAddr).Port
	dir := t.TempDir()
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", dir)
	t.Setenv("PERSONA_BUILTIN_KIRO", "0")
	t.Setenv("PERSONA_BUILTIN_OPENCODE", "0")
	daemon := filepath.Join(dir, "daemon")
	if err := os.MkdirAll(daemon, 0700); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(daemon, fmt.Sprintf("hub_%d.json", port))
	if err := os.WriteFile(name, []byte(fmt.Sprintf(`{"pid":%d,"httpPort":%d,"csrfToken":"local-test"}`, os.Getpid(), port)), 0600); err != nil {
		t.Fatal(err)
	}
	rh := testAgyProgram{find: func() string { return "" }}.at(t, "runtime.sock")
	rh.startAutoCompanions()
	if rh.companions.DesktopStarting() {
		t.Fatal("Desktop started without automatic companions")
	}
	rh.EnableAutoCompanions()
	rh.startAutoCompanions()
	defer rh.stopBridges()
	if !rh.companions.DesktopStarting() {
		t.Fatal("Desktop ignored the auto switch")
	}
	rh.stopBridges()
	if rh.companions.DesktopStarting() {
		t.Fatal("Desktop survived shutdown")
	}
}
