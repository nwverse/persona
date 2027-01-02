//go:build !windows

package cursoracptest_test

import (
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/node/runtimehost"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The bridge names no launcher, yet its connection is what lets the shell's Cursor launcher run assistant chats: a hub
// that listed the launchers before it is told to list them again, or it goes on refusing Cursor. The node here starts no
// companion of its own, so nothing but that connection can send the event.
func TestCursorACPConnectionAnnouncesTheLaunchers(t *testing.T) {
	home := shortTempDir(t, "ca-conn-")
	t.Setenv("HOME", home)
	t.Setenv("PERSONA_HOME", filepath.Join(home, "p"))
	t.Setenv("PERSONA_CURSOR_HOME", filepath.Join(home, ".cursor"))
	t.Setenv("PERSONA_CURSOR_ACP", "")
	installFakeCursorAgent(t)

	cfg := node.DefaultLocalConfig()
	ctx, cancel := context.WithCancel(t.Context())
	transport, err := node.OpenResidentTransport(ctx, cfg)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	conns := make(chan net.Conn, 1)
	attached := make(chan error, 1)
	go func() {
		attached <- node.AttachWithTransport(ctx, func() (*node.Node, error) { return node.New("test") },
			conns, runtimehost.New("test", cfg.RuntimePath, node.RuntimeConfig(cfg.DataDir)), transport)
	}()

	device, manager := net.Pipe()
	hub := rpc.New("fixture-manager", manager)
	var mu sync.Mutex
	var notices []string
	hub.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == "state.load" {
			return map[string]any{"sessions": map[string]any{}}, nil
		}
		return map[string]any{}, nil
	}
	hub.OnEvent = func(event string, params json.RawMessage) {
		if event == "launchers.changed" {
			mu.Lock()
			notices = append(notices, string(params))
			mu.Unlock()
		}
	}
	announced := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), notices...)
	}
	go func() { _ = hub.Serve(ctx, manager) }()
	t.Cleanup(func() {
		cancel()
		_ = manager.Close()
		_ = device.Close()
		transport.Close()
		select {
		case <-attached:
		case <-time.After(8 * time.Second):
			t.Error("the fixture node did not stop in time")
		}
	})
	conns <- device

	// Whether the listed Cursor launcher can run the assistant; false too while it is not listed.
	listed, assistant := false, false
	list := func() error {
		cctx, stop := context.WithTimeout(ctx, 15*time.Second)
		defer stop()
		var res struct {
			Launchers []proto.Launcher `json:"launchers"`
		}
		if err := hub.Call(cctx, "launchers.list", map[string]any{}, &res); err != nil {
			return err
		}
		listed, assistant = false, false
		for _, l := range res.Launchers {
			if l.Name == "cursor" {
				listed, assistant = true, l.Assistant
			}
		}
		return nil
	}
	waitUntil(t, 20*time.Second, "the Cursor launcher", func() bool { return list() == nil && listed })
	if assistant {
		t.Fatal("Cursor can run the assistant before its bridge connected")
	}
	// The list's own background refresh may still announce itself: count from where the announcements have settled.
	before, since := len(announced()), time.Now()
	waitUntil(t, 5*time.Second, "the list's own refresh to settle", func() bool {
		if n := len(announced()); n != before {
			before, since = n, time.Now()
		}
		return time.Since(since) >= 200*time.Millisecond
	})

	conn, err := net.Dial("unix", cfg.RuntimePath)
	if err != nil {
		t.Fatal(err)
	}
	bridged := make(chan struct{})
	bctx, unbridge := context.WithCancel(ctx)
	go func() {
		defer close(bridged)
		_ = cursor.NewACPBridge(home, conn, t.Logf).RunContext(bctx, "test")
	}()
	t.Cleanup(func() { unbridge(); _ = conn.Close(); <-bridged })

	waitUntil(t, 5*time.Second, "launchers.changed for the Cursor bridge", func() bool { return len(announced()) > before })
	if got := announced()[before]; got != "{}" {
		t.Fatalf("launchers.changed carries %s, want {}", got)
	}
	if err := list(); err != nil || !assistant {
		t.Fatalf("after the event: Cursor can run the assistant = %v (%v), want true", assistant, err)
	}
}
