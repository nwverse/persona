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
	"github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/runtimehost"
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
func (p testAgyProgram) host(version, data, path string) *runtimehost.Host {
	return runtimehost.New(version, path, runtimeConfig(data, nil, nil, p, p.settings()))
}

func (p testAgyProgram) at(t testing.TB, path string) *runtimehost.Host {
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
	t.Cleanup(func() { cancel(); rh.WaitDone() })
	return runtimeNodeOn(t, rh)
}

func testProgram(rh *runtimehost.Host) companions.AgyProgram {
	return companions.NewAgyProgram(companions.NewConfig(rh.DataDir(), ownProgram(), light.Home(), distroNodeDir, agentSystemDirs, rh.Logger()), companionEnv{})
}

func enableBridge(rh *runtimehost.Host, name string, on bool) {
	rh.EnableBridge(name, on)
}
func enableAgy(rh *runtimehost.Host, on bool) { enableBridge(rh, agyRuntimeID, on) }

// Both expectation and the asynchronous adoption loop read the pending generation.
// Keep it visible until the test stops its bridge.
func stagePendingCompanions(t testing.TB, entries []sessionhost.Hosted) {
	t.Helper()
	runnerHandover.Lock()
	savedPending, savedAdopting := runnerHandover.pending, runnerHandover.adopting
	runnerHandover.pending = &runnerPending{snap: sessionhost.Snapshot{Companions: entries}}
	runnerHandover.adopting = true
	runnerHandover.Unlock()
	t.Cleanup(func() {
		runnerHandover.Lock()
		runnerHandover.pending, runnerHandover.adopting = savedPending, savedAdopting
		runnerHandover.Unlock()
	})
}

// Stage an inherited process through the same pending snapshot and expectation
// path used before the new host takes the runner stream.
func stageAgy(t testing.TB, rh *runtimehost.Host, instance string, pid int, bin string) {
	stageProcess(t, rh, instance, pid, bin, "")
}

func stageProcess(t testing.TB, rh *runtimehost.Host, instance string, pid int, bin, start string) {
	t.Helper()
	enableAgy(rh, false)
	if instance == "" {
		return
	}
	raw, err := (agy.CompanionState{Instance: instance, Socket: rh.Path(), AgyBin: bin}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	stagePendingCompanions(t, []sessionhost.Hosted{{Conv: "agyc-fixture", Runtime: agy.CompanionRuntime, AdapterBlob: raw, ChildPID: pid, ChildStart: start}})
	enableAgy(rh, true)
	t.Cleanup(func() { enableAgy(rh, false) })
	if got := rh.Companions().AgyStatus().Instance(); got != instance {
		t.Fatalf("expected inherited %q, got %q", instance, got)
	}
}

// agySupervised: the bridge has launched its companion and supervises it, so a stop now sends it a TERM. Its start
// mark comes earlier, mid-launch; a stop then abandons the launch, and the runner kills the companion outright.
func agySupervised(rh *runtimehost.Host) bool {
	return rh.Companions().AgyStatus().PID() > 0
}

func agyPeer(rh *runtimehost.Host, instance string) *runtimeowner.Conn {
	if h := rh.Directory().Runtime(agyRuntimeID); h != nil && h.Facts().Hello().Instance == instance {
		return h
	}
	return nil
}

func failedAgy(t *testing.T, reason string) *runtimehost.Host {
	p := testAgyProgram{find: func() string { return "agy" }, command: func(context.Context, companions.Run, string, string) (*exec.Cmd, error) {
		return nil, errors.New(reason)
	}}
	rh := p.at(t, filepath.Join(t.TempDir(), "runtime.sock"))
	enableAgy(rh, true)
	t.Cleanup(func() { enableAgy(rh, false) })
	waitFor(t, "bridge launch failure", func() bool { return rh.Companions().AgyFailure() != "" })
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
	rh.StartAutoCompanions()
	if rh.Companions().DesktopStarting() {
		t.Fatal("Desktop started without automatic companions")
	}
	rh.EnableAutoCompanions()
	rh.StartAutoCompanions()
	defer rh.Stop()
	if !rh.Companions().DesktopStarting() {
		t.Fatal("Desktop ignored the auto switch")
	}
	rh.Stop()
	if rh.Companions().DesktopStarting() {
		t.Fatal("Desktop survived shutdown")
	}
}
