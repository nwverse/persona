package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Two model.run calls go at once until the hub says otherwise, and node.configure's model_run_slots lets the ones
// already waiting start (#52264). A node.configure that comes after a later one changes nothing, and the count of
// model_run_slots_seq is the connection's: the next one's starts over.
func TestModelRunSlotsFollowNodeConfigure(t *testing.T) {
	node := startDynamicNode(t)
	const runtime = "ext.acme.myagent"
	conn := dialRuntimeSocket(t, node.socket)
	t.Cleanup(func() { _ = conn.Close() })
	peer := rpc.New("model-driver", conn)
	started, finish := make(chan struct{}, 4), make(chan struct{})
	peer.OnRequest = func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
		if method == "driver.invoke" {
			started <- struct{}{}
			select {
			case <-finish:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return map[string]any{"ok": true, "text": "answer"}, nil
	}
	go func() { _ = peer.Serve(node.ctx, conn) }()
	call := func(peer *rpc.Peer, method string, params map[string]any) error {
		ctx, cancel := context.WithTimeout(node.ctx, 30*time.Second)
		defer cancel()
		var reply map[string]any
		return peer.Call(ctx, method, params, &reply)
	}
	if err := call(peer, "runtime.hello", map[string]any{"runtime": runtime, "agent": "acme", "name": "Acme", "launcher": runtime,
		"launchers": []map[string]any{{"name": runtime, "agent": "acme"}},
		"caps":      map[string]any{"start": true, "driver_spi": true},
		"driver": &proto.DriverDescriptorWire{Version: 1, DisplayName: "Acme", ExtID: "acme", RuntimeID: runtime,
			Uses: &proto.DriverUsesWire{ModelInvocation: true}, Behaviors: &proto.DriverBehaviorsWire{ModelRun: true}}}); err != nil {
		t.Fatal(err)
	}
	hub := node.hub
	configure := func(slots proto.ModelRunSlots, seq int64) {
		if err := call(hub, "node.configure", map[string]any{"model_run_slots": slots, "model_run_slots_seq": seq, "claude_dirs": []string{}}); err != nil {
			t.Error(err)
		}
	}
	defer func() { configure(proto.DefaultModelRunSlots, 0) }() // the process's, and a Cleanup would find the node's context canceled
	run := func(timeoutMS int) error {
		return call(hub, "model.run", map[string]any{"launcher": runtime, "prompt": "ping", "timeout_ms": timeoutMS})
	}
	answers := make(chan error, 3)
	start := func() { answers <- run(25_000) }
	wantStarted := func(what string) {
		t.Helper()
		select {
		case <-started:
		case err := <-answers:
			t.Fatalf("%s: answered before it may: %v", what, err)
		case <-time.After(15 * time.Second):
			t.Fatalf("%s did not start", what)
		}
	}
	go start()
	go start()
	wantStarted("the first run")
	wantStarted("the second run")
	wantWait := func(what string) {
		t.Helper()
		var refused *rpc.Error
		if err := run(200); !errors.As(err, &refused) || refused.Code != proto.CodeModelRunTimeout || len(started) != 0 {
			t.Fatalf("%s: %v, %d more started; want it to wait", what, err, len(started))
		}
	}
	wantWait("a third run by default")
	go start()
	configure(3, 7)
	wantStarted("the third run, with three slots")
	configure(1, 6)
	finish <- struct{}{}
	if err := <-answers; err != nil {
		t.Errorf("with three slots: %v", err)
	}
	go start()
	wantStarted("a third run again, one slot having come late")

	hubConn, nodeConn := net.Pipe()
	t.Cleanup(func() { _ = hubConn.Close(); _ = nodeConn.Close() })
	next := rpc.New("hub", hubConn)
	next.OnRequest = func(context.Context, string, json.RawMessage) (any, error) { return map[string]any{}, nil }
	go func() { _ = next.Serve(node.ctx, hubConn) }()
	node.conns <- nodeConn
	hub = next
	configure(1, 1) // its first line is what ends the last connection
	for range 3 {
		if err := <-answers; err == nil {
			t.Error("a run outlived its connection")
		}
	}
	go start()
	wantStarted("the first run of the next connection")
	wantWait("its second, with one slot")
	finish <- struct{}{}
	if err := <-answers; err != nil {
		t.Errorf("with one slot: %v", err)
	}
}
