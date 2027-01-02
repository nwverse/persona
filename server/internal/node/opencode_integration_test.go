package node

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/runtimehost"
	"github.com/nwverse/persona/server/internal/runtimepkg"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

func TestOpencodeSlowHelloLeavesChildAndHealthySocketInPlace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("early checks are for the Unix runtime socket")
	}
	shortHome(t)
	started, stopping, release := opencodeProcess(t)
	defer release()
	config := DefaultLocalConfig()
	transport, err := OpenResidentTransport(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer transport.Close()
	rh := runtimehost.New("test", config.RuntimePath, RuntimeConfig(config.DataDir))
	_, stop := transport.sockets.startLocal(t.Context(), config, rh, newStandby(nil, t.Logf), t.Logf)
	defer stop()
	before, err := os.Lstat(rh.Path())
	if err != nil {
		t.Fatal(err)
	}
	enableBridge(rh, opencodeRuntimeID, true)
	defer func() { release(); enableBridge(rh, opencodeRuntimeID, false) }()
	var instance string
	select {
	case instance = <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("companion did not start")
	}
	// The timeout and shared check are covered in companions. Here a late
	// hello reaches the same real socket and process after that deadline.
	select {
	case <-stopping:
		t.Fatal("slow child stopped")
	case <-time.After(5500 * time.Millisecond):
	}
	rt := dialRuntimeAt(t, rh.Path(), map[string]any{"runtime": opencodeRuntimeID, "instance": instance})
	defer rt.conn.Close()
	if active, ok := rh.Directory().ActiveInstance(opencodeRuntimeID); !ok || active != instance {
		t.Fatalf("the late hello did not register %q (active %q)", instance, active)
	}
	after, err := os.Lstat(rh.Path())
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("health check changed the healthy endpoint: %v", err)
	}
}

// The real supervisor sends TERM to this child. Its acknowledgement holds
// the process open until the test permits shutdown to finish.
func opencodeProcess(t *testing.T) (<-chan string, <-chan struct{}, func()) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX child process")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// Listen on a private socket so the node's own port discovery cannot
	// connect ahead of the child and be mistaken for its startup message.
	l, err := net.Listen("unix", filepath.Join(shortTempDir(t), "control.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	dir := t.TempDir()
	t.Setenv("PERSONA_BUILTIN_OPENCODE", "")
	t.Setenv("PERSONA_BUILTIN_KIRO", "0")
	t.Setenv("PERSONA_OPENCODE_BIN", fakeexe.Write(t, filepath.Join(dir, "opencode"), "#!/bin/sh\nexit 0\n"))
	t.Setenv(runtimepkg.OverrideEnv, dir)
	writeAgy(t, filepath.Join(dir, "persona-opencode-runtime", "opencode", "package.json"), `{"type":"module"}`)
	writeAgy(t, filepath.Join(dir, "persona-opencode-runtime", "opencode", "companion.mjs"), "// test")
	node := filepath.Join(dir, "node")
	t.Setenv("TEST_COMPANION_ADDR", l.Addr().String())
	t.Setenv("TEST_COMPANION_EXE", exe)
	code := `#!/bin/sh
if [ "$1" = "-e" ]; then
  echo 22.19.0
  exit 0
fi
case "$1" in
  */opencode/companion.mjs) ;;
  *) exit 1 ;;
esac
exec "$TEST_COMPANION_EXE" -test.run='^TestOpencodeChild$' -- "$@"
`
	t.Setenv("PERSONA_NODEJS", fakeexe.Write(t, node, code))
	started, stop, release := make(chan string, 1), make(chan struct{}), make(chan struct{})
	finish := sync.OnceFunc(func() { close(release) })
	t.Cleanup(finish)
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		input := bufio.NewScanner(conn)
		if !input.Scan() {
			return
		}
		// This is the first supervisor launch in a fresh host.
		if got, want := input.Text(), fmt.Sprintf("builtin-opencode-%d-1", os.Getpid()); got != want {
			t.Errorf("unexpected OpenCode instance %q, want %q", got, want)
			return
		}
		started <- input.Text()
		if input.Scan() && input.Text() == "stopping" {
			close(stop)
		}
		<-release
	}()
	return started, stop, finish
}

func TestAttachStopsOpencodeBridgeOnShutdown(t *testing.T) {
	home := shortHome(t)
	if err := os.MkdirAll(filepath.Join(home, ".persona"), 0o700); err != nil {
		t.Fatal(err)
	}
	started, bridgeCtxDone, release := opencodeProcess(t)

	ctx, cancel := context.WithCancel(t.Context())
	rh := testRuntimeHost(t, "test", filepath.Join(home, ".persona", "runtime.sock"))
	rh.EnableAutoCompanions()
	attachDone := make(chan struct{})
	var attachErr error
	t.Cleanup(func() {
		release()
		cancel()
		<-attachDone
		enableBridge(rh, opencodeRuntimeID, false)
		rh.WaitDone()
	})

	go func() {
		defer close(attachDone)
		attachErr = attachTestResident(ctx, func() (*Node, error) { return nil, io.EOF }, nil, rh)
	}()

	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("opencode bridge did not start during Attach")
	}

	cancel()
	select {
	case <-bridgeCtxDone:
	case <-time.After(10 * time.Second):
		t.Fatal("opencode bridge context was not cancelled on Attach shutdown")
	}

	select {
	case <-attachDone:
		t.Fatalf("Attach returned before opencode bridge finished stopping (err=%v)", attachErr)
	case <-time.After(100 * time.Millisecond):
	}

	release()
	select {
	case <-attachDone:
		if attachErr != nil {
			t.Fatalf("Attach: %v", attachErr)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Attach did not return after opencode bridge stopped")
	}

}

func TestNodeServeStopsOpencodeBridgeOnShutdown(t *testing.T) {
	home := shortHome(t)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("CODEX_CONFIG_DIR", "")
	t.Setenv("HERDR_CONFIG_PATH", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("PATH", "/usr/bin:/bin")
	started, bridgeCtxDone, release := opencodeProcess(t)

	n, err := New("test")
	if err != nil {
		t.Fatal(err)
	}
	n.autoCompanions = true
	testSetScan(n, func() map[int]claude.ProcEnv { return nil })
	setProcesses(n, func() []codexdiscovery.Process { return nil })
	setCheckedProcesses(n, func() ([]codexdiscovery.Process, bool) { return nil, true })

	ctx, cancel := context.WithCancel(t.Context())
	pr, pw := io.Pipe()
	serveDone := make(chan struct{})
	var serveErr error
	t.Cleanup(func() {
		release()
		_ = pw.Close()
		_ = pr.Close()
		cancel()
		<-serveDone
		if n.runtimeHost != nil {
			enableBridge(n.runtimeHost, opencodeRuntimeID, false)
			n.runtimeHost.WaitDone()
		}
	})

	go func() {
		defer close(serveDone)
		serveErr = serveStandalone(ctx, n, DefaultLocalConfig(), pr, io.Discard)
	}()

	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("opencode bridge did not start during Node.Serve")
	}

	// End the hub stream with EOF without cancelling ctx: Serve must still stop the opencode bridge before returning.
	_ = pw.Close()
	select {
	case <-serveDone:
		t.Fatalf("Node.Serve returned on EOF without stopping opencode bridge (err=%v)", serveErr)
	case <-bridgeCtxDone:
	case <-time.After(10 * time.Second):
		t.Fatal("opencode bridge was not cancelled on Node.Serve EOF")
	}

	select {
	case <-serveDone:
		t.Fatalf("Node.Serve returned before opencode bridge finished stopping (err=%v)", serveErr)
	case <-time.After(100 * time.Millisecond):
	}

	release()
	select {
	case <-serveDone:
	case <-time.After(10 * time.Second):
		t.Fatal("Node.Serve did not return after opencode bridge stopped")
	}

	rh := n.runtimeHost
	if rh == nil {
		t.Fatal("expected standalone runtimehost.Host")
	}
}

// TestOpencodeChild runs only in the subprocess launched by the supervisor.
func TestOpencodeChild(t *testing.T) {
	addr := os.Getenv("TEST_COMPANION_ADDR")
	if addr == "" {
		return
	}
	args := os.Args
	i := slices.Index(args, "--instance")
	if i < 0 || i+1 >= len(args) {
		t.Fatal("missing instance")
	}
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	defer signal.Stop(term)
	conn, err := net.DialTimeout("unix", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintln(conn, args[i+1])
	<-term
	fmt.Fprintln(conn, "stopping")
	_, _ = io.Copy(io.Discard, conn)
}
