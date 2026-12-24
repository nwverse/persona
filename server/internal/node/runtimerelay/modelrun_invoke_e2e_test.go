package runtimerelay_test

import (
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type recordedModelInvoke struct {
	Model     string `json:"model"`
	Prompt    string `json:"prompt"`
	System    string `json:"system"`
	Effort    string `json:"effort"`
	TimeoutMS int    `json:"timeout_ms"`
}

// TestDynamicModelRunReachesDriverInvoke drives the real RuntimeHost socket,
// node RPC and bridge registration. The node must mark the launcher itself and
// dispatch the run through driver.invoke, not a built-in CLI family.
func TestDynamicModelRunReachesDriverInvoke(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PERSONA_HOME", "")
	t.Setenv("HERDR_SOCKET_PATH", filepath.Join(home, "herdr.sock"))

	cfg := node.LocalConfig{
		DataDir:     filepath.Join(home, ".persona"),
		AttachPath:  filepath.Join(home, "attach.sock"),
		HookPath:    filepath.Join(home, "hook.sock"),
		RuntimePath: filepath.Join(home, "runtime.sock"),
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	transport, err := node.OpenResidentTransport(ctx, cfg)
	if err != nil {
		t.Fatalf("open resident transport: %v", err)
	}
	defer transport.Close()

	registry := &agentexec.Registry{}
	if err := agentexec.RegisterBuiltins(registry); err != nil {
		t.Fatalf("register builtins: %v", err)
	}
	rh := node.NewRuntimeHost("test", cfg.DataDir, cfg.RuntimePath)
	rh.SetDriverRegistry(registry)

	hubConn, nodeConn := net.Pipe()
	extra := make(chan net.Conn, 1)
	extra <- nodeConn
	doneAttach := make(chan struct{})
	go func() {
		defer close(doneAttach)
		_ = node.AttachWithTransport(ctx, func() (*node.Node, error) {
			n, err := node.New("test")
			if err == nil {
				n.SetDriverRegistry(registry)
			}
			return n, err
		}, extra, rh, transport)
	}()

	hub := rpc.New("hub", hubConn)
	hub.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
		return map[string]any{}, nil
	}
	doneHub := make(chan struct{})
	go func() {
		defer close(doneHub)
		_ = hub.Serve(ctx, hubConn)
	}()
	defer func() {
		cancel()
		_ = hubConn.Close()
		_ = nodeConn.Close()
		transport.Close()
		select {
		case <-doneAttach:
		case <-time.After(5 * time.Second):
		}
		select {
		case <-doneHub:
		case <-time.After(5 * time.Second):
		}
	}()

	callCtx, callCancel := context.WithTimeout(ctx, 10*time.Second)
	var bindReply map[string]any
	if err := hub.Call(callCtx, "launchers.list", map[string]any{"cache_only": true}, &bindReply); err != nil {
		callCancel()
		t.Fatalf("bind node with launchers.list: %v", err)
	}
	callCancel()

	runtimeConn := dialRuntimeSocket(t, cfg.RuntimePath)
	defer runtimeConn.Close()
	runtimePeer := rpc.New("model-driver", runtimeConn)
	invokes := make(chan recordedModelInvoke, 4)
	runtimePeer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		if method != "driver.invoke" {
			return map[string]any{"ok": true}, nil
		}
		var req recordedModelInvoke
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, err
		}
		invokes <- req
		return map[string]any{"ok": true, "text": "dynamic answer", "model": "acme-model"}, nil
	}
	go func() { _ = runtimePeer.Serve(ctx, runtimeConn) }()

	descriptor := &proto.DriverDescriptorWire{
		Version:      1,
		DisplayName:  "Acme Model Driver",
		ExtID:        "acme",
		RuntimeID:    "ext.acme.model",
		EffortLevels: []proto.DriverEffortLevel{proto.DriverEffortHigh},
		Uses:         &proto.DriverUsesWire{ModelInvocation: true},
		Behaviors:    &proto.DriverBehaviorsWire{ModelRun: true},
	}
	hello := map[string]any{
		"runtime":  "ext.acme.model",
		"agent":    "acme",
		"name":     "Acme Model Runtime",
		"launcher": "acme-model",
		"launchers": []map[string]any{
			{"name": "acme-model", "agent": "acme", "display_name": "Acme Model"},
		},
		"caps":   map[string]any{"start": true, "send": true, "interrupt": true, "close": true, "driver_spi": true},
		"driver": descriptor,
	}
	callCtx, callCancel = context.WithTimeout(ctx, 10*time.Second)
	var helloReply map[string]any
	if err := runtimePeer.Call(callCtx, "runtime.hello", hello, &helloReply); err != nil {
		callCancel()
		t.Fatalf("runtime.hello: %v", err)
	}
	callCancel()

	listed := listLaunchers(t, ctx, hub)
	launcher := findLauncher(listed, "acme-model")
	if launcher == nil || !launcher.ModelRun {
		t.Fatalf("verified dynamic launcher ModelRun = %v, want true: %+v", launcher, listed)
	}

	callCtx, callCancel = context.WithTimeout(ctx, 20*time.Second)
	var answer proto.ModelRunAnswer
	err = hub.Call(callCtx, "model.run", map[string]any{
		"launcher": "acme-model",
		"model":    "acme-model",
		"prompt":   "hello driver",
		"system":   "be concise",
		"effort":   "high",
	}, &answer)
	callCancel()
	if err != nil {
		t.Fatalf("model.run: %v", err)
	}
	if answer.Text != "dynamic answer" || answer.Model != "acme-model" {
		t.Fatalf("model.run answer = %+v", answer)
	}
	select {
	case req := <-invokes:
		if req.Model != "acme-model" || req.Prompt != "hello driver" || req.System != "be concise" || req.Effort != "high" {
			t.Fatalf("driver.invoke request = %+v", req)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("model.run did not reach driver.invoke")
	}

	callCtx, callCancel = context.WithTimeout(ctx, 10*time.Second)
	err = hub.Call(callCtx, "model.run", map[string]any{
		"launcher": "acme-model",
		"prompt":   "unsupported effort",
		"effort":   "low",
	}, &answer)
	callCancel()
	if err == nil {
		t.Fatal("model.run accepted an effort absent from the dynamic descriptor")
	}
	select {
	case req := <-invokes:
		t.Fatalf("invalid effort reached driver.invoke: %+v", req)
	default:
	}

	_ = runtimeConn.Close()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, _, _, ok := agentexec.LookupDynamicModelInvoker(registry, "ext.acme.model", "acme"); !ok {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("dynamic model invoker remained admitted after runtime disconnect")
}
