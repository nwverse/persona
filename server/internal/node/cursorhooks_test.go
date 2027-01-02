package node

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Node startup (Serve) must not write ~/.cursor/hooks.json or block on cursorHookBin's version probe simply because
// Cursor is installed on the machine.
func TestCursorHooksNotInstalledOnServeWhenDisabled(t *testing.T) {
	home := shortHome(t)
	dir := filepath.Join(home, ".persona")
	t.Setenv("PERSONA_HOME", dir)
	t.Setenv("PERSONA_CURSOR_HOME", "")
	t.Setenv("PERSONA_SPLIT_PROGRAMS", "")
	if err := os.MkdirAll(filepath.Join(home, ".cursor"), 0o755); err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	personad, personaNode := filepath.Join(binDir, "personad"), filepath.Join(binDir, "persona-node")
	for _, p := range []string{personad, personaNode} {
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	var buildCalls atomic.Int32
	t.Cleanup(setCursorHookBuildForTest(func(ctx context.Context, _ string) (string, error) {
		buildCalls.Add(1)
		<-ctx.Done()
		return "", ctx.Err()
	}))

	n, err := New("test")
	if err != nil {
		t.Fatal(err)
	}
	n.bin = personad
	t.Cleanup(n.sessionLaunch.Close)
	n.logger.SetOutput(io.Discard)

	ctx, cancel := context.WithCancel(context.Background())
	n2hR, n2hW := io.Pipe()
	h2nR, h2nW := io.Pipe()
	hub := rpc.New("h", h2nW)
	hub.OnRequest = func(context.Context, string, json.RawMessage) (any, error) { return map[string]any{}, nil }
	serveDone := make(chan error, 1)
	go func() { serveDone <- n.Serve(ctx, h2nR, n2hW, nil) }()
	go func() { _ = hub.Serve(ctx, n2hR) }()

	cctx, ccancel := context.WithTimeout(ctx, 2*time.Second)
	defer ccancel()
	var info proto.NodeInfo
	if err := hub.Call(cctx, "node.info", map[string]any{}, &info); err != nil {
		t.Fatalf("node.info: %v", err)
	}

	cancel()
	_ = h2nW.Close()
	_ = n2hW.Close()
	<-serveDone

	if buildCalls.Load() != 0 {
		t.Fatalf("Serve called cursorHookBuild %d time(s), want 0", buildCalls.Load())
	}
	if _, err := os.Stat(cursor.HooksFile(n.home)); !os.IsNotExist(err) {
		t.Fatalf("Serve wrote %s even though Cursor was disabled", cursor.HooksFile(n.home))
	}
}

// Cursor hooks are installed asynchronously when Cursor is enabled (history turned on or a Cursor launcher
// configured), and synchronously right before launch via ensureCursorHooksForLaunch.
func TestCursorHooksInstallOnEnableOrLaunchOnly(t *testing.T) {
	setup := func(t *testing.T) (*Node, string, string) {
		t.Helper()
		n, home := testNode(t)
		t.Setenv("PERSONA_CURSOR_HOME", "")
		t.Setenv("PERSONA_SPLIT_PROGRAMS", "")
		if err := os.MkdirAll(filepath.Join(home, ".cursor"), 0o755); err != nil {
			t.Fatal(err)
		}
		binDir := filepath.Join(n.dir, "bin")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		personad, personaNode := filepath.Join(binDir, "personad"), filepath.Join(binDir, "persona-node")
		for _, p := range []string{personad, personaNode} {
			if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		n.bin = personad
		return n, personad, personaNode
	}

	t.Run("history enabled installs asynchronously without blocking caller", func(t *testing.T) {
		n, _, _ := setup(t)
		started := make(chan struct{}, 2)
		release := make(chan struct{})
		restoreHookBuild := setCursorHookBuildForTest(func(_ context.Context, _ string) (string, error) {
			select {
			case started <- struct{}{}:
			default:
			}
			<-release
			return "v1", nil
		})
		waitCh := make(chan func(), 1)
		t.Cleanup(func() {
			select {
			case <-release:
			default:
				close(release)
			}
			select {
			case wait := <-waitCh:
				wait()
			default:
			}
			restoreHookBuild()
		})

		done := make(chan struct{})
		go func() {
			waitCh <- n.setCursorHistory(true)
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("setCursorHistory(true) blocked on cursorHookBuild")
		}
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("background hook installation did not start")
		}
		close(release)
		(<-waitCh)()

		if st, err := cursor.ECursorHooksState(cursor.HooksFile(n.home), cursor.ECursorHooksWanted(n.bin, n.dir, n.home, stableAgyHookBinIn)); err != nil || st != "installed" {
			t.Fatalf("hooks state after history enable = %q, %v", st, err)
		}
	})

	t.Run("configured Cursor launcher installs hooks, non-Cursor launchers do not", func(t *testing.T) {
		n, _, _ := setup(t)
		t.Cleanup(setCursorHookBuildForTest(func(_ context.Context, _ string) (string, error) { return "v1", nil }))

		(n.setCatalog([]proto.ManagedLauncher{{Name: "claude-gw", Agent: "claude"}, {Name: "codex-gw", Agent: "codex"}}))()
		if _, err := os.Stat(cursor.HooksFile(n.home)); !os.IsNotExist(err) {
			t.Fatal("non-Cursor catalog installed Cursor hooks")
		}

		(n.setCatalog([]proto.ManagedLauncher{{Name: "work-cursor", Agent: cursorAgent}}))()
		if st, err := cursor.ECursorHooksState(cursor.HooksFile(n.home), cursor.ECursorHooksWanted(n.bin, n.dir, n.home, stableAgyHookBinIn)); err != nil || st != "installed" {
			t.Fatalf("hooks state after Cursor catalog = %q, %v", st, err)
		}

		if err := os.Remove(cursor.HooksFile(n.home)); err != nil {
			t.Fatal(err)
		}
		(n.setManaged([]proto.ManagedLauncher{{Name: "legacy-cursor", Agent: cursorAgent}}))()
		if st, err := cursor.ECursorHooksState(cursor.HooksFile(n.home), cursor.ECursorHooksWanted(n.bin, n.dir, n.home, stableAgyHookBinIn)); err != nil || st != "installed" {
			t.Fatalf("hooks state after Cursor managed launchers = %q, %v", st, err)
		}
	})

	t.Run("ensureCursorHooksForLaunch installs even when history and managed launchers are off", func(t *testing.T) {
		n, _, _ := setup(t)
		t.Cleanup(setCursorHookBuildForTest(func(_ context.Context, _ string) (string, error) { return "v1", nil }))

		n.cursor.EnsureHooksForLaunch(n.cursorHookSettings(), n.logf)
		if st, err := cursor.ECursorHooksState(cursor.HooksFile(n.home), cursor.ECursorHooksWanted(n.bin, n.dir, n.home, stableAgyHookBinIn)); err != nil || st != "installed" {
			t.Fatalf("hooks state after launch install = %q, %v", st, err)
		}
	})
}

func setCursorHookBuildForTest(fn func(context.Context, string) (string, error)) func() {
	return cursor.SetHookBuildForTest(fn)
}
