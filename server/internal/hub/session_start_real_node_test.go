//go:build !windows

package hub

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The HTTP handler, manager, node, filesystem and runtime socket are real.
// Only the last runtime is a fixture. Never run a developer's installed CLI.
func TestSessionStartFolderOnStandaloneNode(t *testing.T) {
	home, err := os.MkdirTemp("", "start-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("PATH", "/usr/bin:/bin")
	n, err := node.New("test")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "/usr/bin:/bin")
	config := node.LocalConfig{DataDir: filepath.Join(home, "data"), AttachPath: filepath.Join(home, "attach.sock"), HookPath: filepath.Join(home, "hook.sock"), RuntimePath: filepath.Join(home, "runtime.sock")}
	if err := os.MkdirAll(config.DataDir, 0700); err != nil {
		t.Fatal(err)
	}
	h := newTestHub(t)
	names := []string{"claude", "codex", "agy"}
	cfg := MachineConfig{ID: "box"}
	var offers []map[string]string
	for _, name := range names {
		alias := "test-start-" + name
		cfg.Launchers = append(cfg.Launchers, assistantwire.ConfiguredLauncher{Launcher: proto.Launcher{Name: alias, Agent: name, Source: "zshrc"}, AgentType: name})
		offers = append(offers, map[string]string{"name": alias, "agent": name})
	}
	m := newMachine(h, cfg)
	registerMachine(h, m)
	readNode, writeNode := io.Pipe()
	readHub, writeHub := io.Pipe()
	peer := rpc.New("test-hub", writeNode)
	peer.OnRequest = func(ctx context.Context, method string, p json.RawMessage) (any, error) {
		if method == "state.load" {
			return map[string]any{"sessions": map[string]any{}}, nil
		}
		if method == "state.put" {
			return map[string]any{}, nil
		}
		return m.onRequest(ctx, method, p)
	}
	peer.OnEvent = m.onEvent
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	t.Cleanup(func() {
		cancel()
		_ = writeNode.Close()
		_ = writeHub.Close()
		_ = readNode.Close()
		_ = readHub.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("standalone node did not stop")
		}
	})
	go func() { _ = peer.Serve(ctx, readHub) }()
	go func() { done <- node.ServeStandalone(ctx, n, config, readNode, writeHub) }()
	m.mu.Lock()
	m.peer, m.online, m.info.Home = peer, true, home
	m.mu.Unlock()
	ready, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	var info proto.NodeInfo
	if err := peer.Call(ready, "node.info", map[string]any{}, &info); err != nil {
		t.Fatal(err)
	}
	// Open the listing gate through the current manager handshake. The
	// legacy sessions.list fallback also scans unrelated local engines.
	if err := peer.Call(ready, "node.configure", map[string]any{
		"machine_id": "box", "persona_started_sessions_only": true,
		"botmux": false, "herdr_autostart": false,
	}, nil); err != nil {
		t.Fatal(err)
	}
	c, err := net.DialTimeout("unix", config.RuntimePath, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	companion := rpc.New("fixture", c)
	var calls atomic.Int32
	dir := filepath.Join(home, ".cache", "checks", "project")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	valid := filepath.Join(home, "project")
	if err := os.Mkdir(valid, 0700); err != nil {
		t.Fatal(err)
	}
	companion.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method != "session.start" {
			return map[string]any{}, nil
		}
		calls.Add(1)
		var p struct{ Cwd, Launcher, Prompt string }
		if json.Unmarshal(raw, &p) != nil || p.Cwd != valid || p.Prompt != "Check the project" {
			return nil, errors.New("wrong start at runtime boundary")
		}
		return map[string]any{"session": proto.Session{SessionID: "accepted-" + p.Launcher, Agent: p.Launcher, Cwd: p.Cwd, Status: proto.StatusIdle}}, nil
	}
	go func() { _ = companion.Serve(ctx, c) }()
	if err := companion.Call(ready, "runtime.hello", map[string]any{"runtime": "test-runtime", "name": "Local test", "launchers": offers, "caps": map[string]bool{"start": true, "send": true}}, nil); err != nil {
		t.Fatal(err)
	}
	connectAssistant(t, h)
	for i, name := range names {
		launcher := "test-start-" + name
		req := func(cwd string) (int, map[string]any) {
			t.Helper()
			body, _ := json.Marshal(map[string]any{"machine_id": "box", "cwd": cwd, "launcher": launcher, "prompt": "Check the project"})
			w := modelsRequest(h, http.MethodPost, "/api/v1/sessions", string(body))
			var reply map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
				t.Fatal(err)
			}
			return w.Code, reply
		}
		for attempt := 1; attempt <= 3; attempt++ {
			status, reply := req(dir)
			t.Logf("%s attempt=%d status=%d code=%v delivered=%v dispatches=%d", launcher, attempt, status, reply["code"], reply["delivered"], calls.Load()-int32(i))
			if status != 400 || reply["code"] != "directory_missing" || reply["delivered"] != "none" || reply["directory"] != dir || int(calls.Load()) != i {
				t.Fatalf("deleted directory reached dispatch or returned the wrong refusal: %d %v", status, reply)
			}
		}
		status, reply := req(valid)
		session, _ := reply["session"].(map[string]any)
		t.Logf("%s recovery status=%d dispatches=%d correct_folder=%v", launcher, status, calls.Load()-int32(i), session["cwd"] == valid)
		if status != 200 || session["cwd"] != valid || session["session_id"] == "" || session["session_id"] == nil || int(calls.Load()) != i+1 {
			t.Fatalf("corrected start failed: %d %v", status, reply)
		}
	}
}
