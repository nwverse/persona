//go:build windows && (!node_shard || node_runtime)

package node

import (
	"context"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/runtimehost"
	"github.com/tailscale/go-winio"
)

// Node.js on Windows cannot reach the Unix socket, so the host also listens on a named pipe, tells the runtimes it
// starts that pipe, and serves a runtime that dials it as it serves one on the socket.
func TestRuntimePipeServesRuntimes(t *testing.T) {
	rh := sharedHost(t)
	if !strings.HasPrefix(rh.PipeName(), `\\.\pipe\persona-runtime-`) {
		t.Fatalf("pipe %q", rh.PipeName())
	}
	if rh.DialPath() != rh.PipeName() {
		t.Fatalf("runtimes are told %q, not the pipe %q", rh.DialPath(), rh.PipeName())
	}
	timeout := 5 * time.Second
	c, err := winio.DialPipe(rh.PipeName(), &timeout)
	if err != nil {
		t.Fatal(err)
	}
	rt := runtimeOn(t, c, dshHello())
	if p, _ := rt.helloR["protocol"].(float64); int(p) != runtimehost.Protocol {
		t.Fatalf("hello over the pipe answered %v", rt.helloR)
	}
	waitFor(t, "the runtime on the pipe listed as ready", func() bool { return len(rh.Directory().Ready()) == 1 })
	if s := rh.Directory().Launchers(); len(s) != 1 || s[0].Name != "dsh" {
		t.Fatalf("launchers %+v", s)
	}
}

// Each host gets a pipe of its own, so two nodes (or a name someone made first) never meet.
func TestRuntimePipeNamesDiffer(t *testing.T) {
	a, b := sharedHost(t), sharedHost(t)
	if a.PipeName() == "" || a.PipeName() == b.PipeName() {
		t.Fatalf("pipes %q and %q", a.PipeName(), b.PipeName())
	}
}

// Across a Windows Spawn handover, the outgoing runtimehost.Host saves its pipe name inside the protected
// handover directory and closes its listener cleanly, and the replacement runtimehost.Host reclaims the
// exact same pipe name so surviving companion runtimes can reconnect.
func TestRuntimePipeHandoverCleanRebuild(t *testing.T) {
	root := shortTempDir(t) // its runtime socket, <root>\run\sock\runtime.sock, stays under 108 bytes (#32723)
	sockDir := PrivateSocketDir(root)
	if err := nodekit.EnsurePrivateDir(sockDir); err != nil {
		t.Fatal(err)
	}
	handoverDir := WindowsHandoverDir(root)

	ctx1, cancel1 := context.WithCancel(context.Background())
	rh1 := testRuntimeHost(t, "v1", filepath.Join(sockDir, "runtime.sock"))
	rh1.Logger().SetOutput(io.Discard)
	if err := listenTestRuntime(ctx1, rh1); err != nil {
		cancel1()
		t.Fatal(err)
	}
	pipe1 := rh1.PipeName()
	if !agy.ValidRuntimePipeName(pipe1) {
		cancel1()
		t.Fatalf("invalid first pipe name %q", pipe1)
	}
	if err := agy.SaveRuntimePipeHandover(handoverDir, pipe1, nodekit.EnsurePrivateDir); err != nil {
		cancel1()
		t.Fatalf("SaveRuntimePipeHandover: %v", err)
	}
	// Cleanly tear down the outgoing host before spawning the replacement.
	cancel1()
	rh1.WaitClosed()

	reclaimed, err := agy.TakeRuntimePipeHandover(handoverDir)
	if err != nil || reclaimed != pipe1 {
		t.Fatalf("TakeRuntimePipeHandover = (%q, %v), want (%q, nil)", reclaimed, err, pipe1)
	}
	// One-shot: a second read sees nothing left behind.
	if again, err := agy.TakeRuntimePipeHandover(handoverDir); err != nil || again != "" {
		t.Fatalf("second TakeRuntimePipeHandover = (%q, %v), want empty", again, err)
	}

	ctx2, cancel2 := context.WithCancel(context.Background())
	rh2 := testRuntimeHost(t, "v2", filepath.Join(sockDir, "runtime.sock"))
	rh2.Logger().SetOutput(io.Discard)
	rh2.SetHandoverPipe(reclaimed)
	if err := listenTestRuntime(ctx2, rh2); err != nil {
		cancel2()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel2()
		rh2.WaitClosed()
	})
	if rh2.PipeName() != pipe1 {
		t.Fatalf("rebuilt pipe = %q, want reclaimed %q", rh2.PipeName(), pipe1)
	}

	timeout := 5 * time.Second
	c, err := winio.DialPipe(pipe1, &timeout)
	if err != nil {
		t.Fatalf("dial rebuilt runtime pipe %q: %v", pipe1, err)
	}
	rt := runtimeOn(t, c, dshHello())
	if p, _ := rt.helloR["protocol"].(float64); int(p) != runtimehost.Protocol {
		t.Fatalf("hello over rebuilt pipe answered %v", rt.helloR)
	}
}
