package companions

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/netdiag"
	"github.com/nwverse/persona/server/internal/node/resident/runtimeowner"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/runtimepkg"
)

const desktopID = runtimeextras.AgyDesktopRuntimeID

type desktopBridge struct {
	lifecycle
	*resources
	platform                                                                     string
	find                                                                         func() (agy.DesktopBridgeHub, bool)
	command                                                                      func(context.Context, Run, agy.DesktopBridgeHub, string) (*exec.Cmd, error)
	now                                                                          func() time.Time
	after                                                                        func(time.Duration) <-chan time.Time
	restartMin, restartMax, failedMax, probeEvery, steady, stopWait, startSettle time.Duration
}

func newDesktop(r *resources) *desktopBridge {
	b := &desktopBridge{resources: r, platform: runtime.GOOS, command: r.desktopCommand,
		now: time.Now, after: time.After, restartMin: time.Second, restartMax: time.Minute, failedMax: time.Hour,
		probeEvery: 15 * time.Second, steady: 5 * time.Minute, stopWait: 3 * time.Second, startSettle: 2 * time.Second}
	b.find = func() (agy.DesktopBridgeHub, bool) { return findDesktop(b.platform, r.home, DesktopHubAlive) }
	return b
}

func supported(plat string) bool { return plat == "darwin" || plat == "linux" }

func (b *desktopBridge) enable(on bool) {
	run := b.local.CompanionRun()
	b.lifecycleMu.Lock()
	defer b.lifecycleMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if on && !supported(b.platform) || on == (b.cancel != nil) {
		return
	}
	if !on {
		b.stopLocked()
		return
	}
	ctx, done, wake := b.startLocked(run)
	go agy.DesktopBridgeLoop(b.deps(run), ctx, done, wake)
}

// DesktopHubAlive verifies that the PID recorded in hub_<port>.json is a live process owned by the current user
// and that 127.0.0.1:<port> is accepting TCP connections.
func DesktopHubAlive(pid, port int) bool {
	if !osproc.AliveMine(pid) {
		return false
	}
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 250*time.Millisecond)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

func findDesktop(platform, home string, alive func(int, int) bool) (agy.DesktopBridgeHub, bool) {
	if supported(platform) {
		for _, dir := range panebind.DesktopDataDirs(os.Getenv("ANTIGRAVITY_APP_DATA_DIR"), home) {
			if hub, ok := panebind.ReadLiveDesktopHub(dir, agy.DesktopFileOwnedByCurrentUser, alive); ok {
				return agy.DesktopBridgeHub{Dir: hub.Dir, PID: hub.PID, HTTPPort: hub.HTTPPort}, true
			}
		}
	}
	return agy.DesktopBridgeHub{}, false
}

func (r *resources) desktopCommand(ctx context.Context, run Run, hub agy.DesktopBridgeHub, instance string) (*exec.Cmd, error) {
	pkg, err := runtimepkg.Load(agyPackage)
	if err != nil {
		return nil, err
	}
	if pkg == nil {
		return nil, errors.New("this personad carries no Antigravity runtime package (built without go generate ./internal/runtimepkg)")
	}
	dir, err := light.WritePackageWithReservation(filepath.Join(r.dataDir, "runtime-packages", agyPackage+"-builtin"), pkg, true)
	if err != nil {
		return nil, fmt.Errorf("write Antigravity runtime: %w", err)
	}
	js, err := r.findJS(ctx)
	if err != nil {
		return nil, err
	}
	args := []string{
		filepath.Join(dir, "antigravity", "desktop.mjs"),
		"--socket", run.dial,
		"--desktop-dir", hub.Dir,
		"--parent-stdin",
	}
	if instance != "" {
		args = append(args, "--instance", instance)
	}
	cmd := exec.Command(js.Path(), args...)
	cmd.Env = secgate.WithOpGuardEnv(js.Env(netdiag.SetEnvVar(slices.Clone(os.Environ()), "PERSONA_RUNTIME_SOCKET", run.dial)), r.dataDir)
	cmd.Dir = dir
	return cmd, nil
}

func (b *desktopBridge) admit(ctx context.Context, in runtimeowner.CandidateView, a *Admission) error {
	hello := in.Hello()
	if in.Daemon() || !runtimeowner.IsAgyDesktopRuntimeHello(hello) {
		return nil
	}
	instance, pid := b.current()
	if instance == "" {
		return nil
	}
	named := hello.Runtime == desktopID
	if named && hello.Instance == instance && in.Conn().StartedAs(pid) {
		a.confirm(&b.lifecycle, instance)
		return nil
	}
	return a.takeOver(ctx, "antigravity-desktop", &b.lifecycle, b.peers, instance, named, true)
}

func (b *desktopBridge) left(in runtimeowner.CandidateView) bool {
	if in.Daemon() || !runtimeowner.IsAgyDesktopRuntimeHello(in.Hello()) {
		return false
	}
	b.wake()
	return true
}

func (b *desktopBridge) peers(instance string) selection {
	var s selection
	for _, p := range b.dir.Candidates() {
		h := p.Hello()
		named := h.Runtime == desktopID
		if p.Daemon() && !named || !p.Daemon() && !runtimeowner.IsAgyDesktopRuntimeHello(h) {
			continue
		}
		if !p.Daemon() && named && instance != "" && h.Instance == instance {
			s.consider(p)
		} else {
			s.external = true
		}
	}
	return s
}

func (b *desktopBridge) connectedDesktop() bool {
	return b.peers("").external || b.local.Reserved(desktopID)
}

func randHex(n int) string {
	buf := make([]byte, n)
	rand.Read(buf)
	return hex.EncodeToString(buf)
}

// desktopBridgeProcess adapts *exec.Cmd to the agy bridge process port.
type desktopBridgeProcess struct {
	cmd *exec.Cmd
}

func (p desktopBridgeProcess) StdoutPipe() (io.ReadCloser, error) { return p.cmd.StdoutPipe() }

func (p desktopBridgeProcess) StdinPipe() (io.WriteCloser, error) { return p.cmd.StdinPipe() }

func (p desktopBridgeProcess) RedirectStderr() { p.cmd.Stderr = p.cmd.Stdout }

func (p desktopBridgeProcess) Start() error { return p.cmd.Start() }

func (p desktopBridgeProcess) Wait() error { return p.cmd.Wait() }

func (p desktopBridgeProcess) Pid() int { return p.cmd.Process.Pid }

func (p desktopBridgeProcess) StateString() string {
	if p.cmd.ProcessState != nil {
		return p.cmd.ProcessState.String()
	}
	return ""
}

// desktopBridgeConn adapts a runtime connection to the agy peer drain port.
type desktopBridgeConn struct {
	c *runtimeowner.Conn
}

func (p desktopBridgeConn) SuspendCalls() { p.c.Peer().SuspendCalls() }

func (p desktopBridgeConn) Pending() int { return p.c.Peer().Pending() }

func (p desktopBridgeConn) ResumeCalls() { p.c.Peer().ResumeCalls() }

func (b *desktopBridge) deps(run Run) agy.DesktopBridgeDeps {
	return agy.DesktopBridgeDeps{
		Now:   func() time.Time { return b.now() },
		After: func(d time.Duration) <-chan time.Time { return b.after(d) },

		RestartMin:    func() time.Duration { return b.restartMin },
		RestartMax:    func() time.Duration { return b.restartMax },
		FailedMax:     func() time.Duration { return b.failedMax },
		ProbeEvery:    func() time.Duration { return b.probeEvery },
		Steady:        func() time.Duration { return b.steady },
		StopTimeout:   func() time.Duration { return b.stopWait },
		StartSettle:   func() time.Duration { return b.startSettle },
		MissingToStop: func() int { return 2 },

		Logger: func(format string, args ...any) { b.logger.Printf(format, args...) },
		Path:   func() string { return run.path },

		FindHub:   b.find,
		Connected: b.connectedDesktop,
		State: func() (string, bool, bool) {
			b.mu.Lock()
			defer b.mu.Unlock()
			return b.instance, b.hello.received, b.cancel != nil
		},
		NewInstance: func() string {
			return fmt.Sprintf("builtin-agydesktop-%d-%d-%s", os.Getpid(), b.seq.Add(1), randHex(8))
		},
		BeginInstance: b.begin, EndInstance: b.end,
		StartHelloWatch: func(ctx context.Context, instance string, pid int) func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			if b.instance != instance {
				return func() {}
			}
			b.pid = pid
			return b.hello.watch(ctx, run, &b.checks, nil)
		},
		ConnectedInstance: b.connected,
		StartCommand: func(ctx context.Context, hub agy.DesktopBridgeHub, instance string) (agy.DesktopBridgeProcess, error) {
			cmd, err := b.command(ctx, run, hub, instance)
			if err != nil {
				return nil, err
			}
			cmd.SysProcAttr = osproc.GroupAttr()
			return desktopBridgeProcess{cmd: cmd}, nil
		},
		LogLines:    func(r io.Reader, emit func(string)) { light.LogLines(r, emit) },
		StopProcess: func(pid int, force bool) error { return osproc.StopGroup(pid, force) },

		Peers: func(instance string) (agy.DesktopBridgePeer, bool) {
			s := b.peers(instance)
			builtin, external := s.builtin.Conn(), s.external
			if builtin == nil {
				return nil, external
			}
			return desktopBridgeConn{c: builtin}, external
		},
		Evict: func(conn agy.DesktopBridgePeer, reason string) {
			if conn == nil {
				return
			}
			conn.(desktopBridgeConn).c.End(errors.New(reason))
		},
	}
}

func (b *desktopBridge) joined(in runtimeowner.CandidateView) {
	if b.left(in) {
		b.local.EnsureDesktopMCP()
	}
}
