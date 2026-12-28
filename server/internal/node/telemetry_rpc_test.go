package node

import (
	"context"
	"encoding/json"
	"net"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/telemetry"
)

func TestNodeRPCSpanName(t *testing.T) {
	for _, tc := range []struct {
		method string
		want   string
	}{
		{"session.items", telemetry.SpanNodeSessionItems},
		{"session.info", telemetry.SpanNodeSessionInfo},
		{"herdr.server.status", telemetry.SpanNodeMachineHerdr},
		{"herdr.server.start", telemetry.SpanNodeMachineHerdr},
		{"herdr.sessions.list", telemetry.SpanNodeMachineHerdr},
		{"ping", ""},
		{"session.send", ""},
		{"telemetry.spans", ""},
	} {
		if got := nodeRPCSpanName(tc.method); got != tc.want {
			t.Errorf("nodeRPCSpanName(%q) = %q, want %q", tc.method, got, tc.want)
		}
	}
}

func TestNodeHandleEmitsNodeRPCSpansAndRuntimeSendSpans(t *testing.T) {
	const (
		traceHex  = "4bf92f3577b34da6a3ce929d0e0e4736"
		parentHex = "00f067aa0ba902b7"
		tp        = "00-" + traceHex + "-" + parentHex + "-01"
	)
	run := telemetry.StartNode("v2.0.0", nil, t.Logf)
	if run == nil {
		t.Fatal("node relay telemetry did not start")
	}
	// Arm the relay queue the way a manager pull does.
	if _, err := telemetry.TakeRelayed(context.Background(), nil); err != nil {
		t.Fatal(err)
	}

	n, hub := runtimeNode(t)
	assistantHub(hub)
	hello := assistantRuntimeHello()
	hello["runtime"], hello["agent"], hello["launcher"] = "agy", "agy", "agy"
	hello["launchers"] = []map[string]any{{"name": "agy", "agent": "agy", "models": []map[string]any{{"id": "runtime-model"}}}}
	rt := dialRuntime(t, n, hello)
	rt.answer = func(method string, _ json.RawMessage) (any, error) {
		switch method {
		case "session.send":
			return map[string]any{
				"ok": true,
				"timing": map[string]float64{
					"turn": 1, "credentials": 2, "worker": 3, "process": 4, "session": 5, "sent": 6, "ready": 8,
				},
			}, nil
		case "session.info":
			return map[string]any{"session": map[string]any{"session_id": "agy-rt-1", "status": "idle"}}, nil
		case "session.items":
			return map[string]any{"items": []any{}, "has_more": false}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	}
	if err := rt.peer.Notify("runtime.sessions", map[string]any{
		"sessions": []map[string]any{{"session_id": "agy-rt-1", "cwd": n.home, "status": "idle", "agent": "agy"}},
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "runtime owns session", func() bool {
		h, _, _ := n.runtimes.belongs("agy-rt-1")
		return h != nil
	})

	mgrSide, nodeSide := net.Pipe()
	defer mgrSide.Close()
	defer nodeSide.Close()
	mgr, nodePeer := rpc.New("mgr", mgrSide), rpc.New("node", nodeSide)
	nodePeer.AcceptTrace = true
	nodePeer.OnRequest = n.handle
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = mgr.Serve(ctx, mgrSide) }()
	go func() { _ = nodePeer.Serve(ctx, nodeSide) }()

	tracedCtx := rpc.WithTrace(ctx, tp)
	call := func(method string, params any) {
		t.Helper()
		var out json.RawMessage
		if err := mgr.Call(tracedCtx, method, params, &out); err != nil {
			t.Fatalf("%s failed: %v", method, err)
		}
	}
	call("session.info", map[string]any{"session_id": "agy-rt-1"})
	call("session.items", map[string]any{"session_id": "agy-rt-1"})
	call("herdr.server.status", map[string]any{})
	call("session.send", map[string]any{"session_id": "agy-rt-1", "text": "hello agy", "client_msg_id": "msg-agy-1"})

	// Flush span queue into the node relay before draining.
	run.Stop()
	relayed, err := telemetry.TakeRelayed(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]proto.RelaySpan{}
	for _, s := range relayed.Spans {
		byName[s.Name] = s
	}
	for _, wantName := range []string{
		telemetry.SpanNodeSessionInfo,
		telemetry.SpanNodeSessionItems,
		telemetry.SpanNodeMachineHerdr,
		"message.node",
	} {
		s, ok := byName[wantName]
		if !ok {
			t.Fatalf("missing relayed span %q; got %+v", wantName, relayed.Spans)
		}
		if string(s.TraceID) != traceHex || string(s.ParentID) != parentHex {
			t.Errorf("%s: trace=%s parent=%s, want %s/%s", wantName, s.TraceID, s.ParentID, traceHex, parentHex)
		}
	}
	sendSpan := byName["message.node"]
	if sendSpan.Strings["persona.node.route"] != "runtime" {
		t.Errorf("message.node route = %q, want runtime", sendSpan.Strings["persona.node.route"])
	}
	for _, phaseKey := range []string{
		"persona.node.t.runtime_called",
		"persona.node.t.runtime_answered",
		"persona.node.t.runtime_turn",
		"persona.node.t.runtime_sent",
		"persona.node.t.input_written",
	} {
		if _, ok := sendSpan.Ints[phaseKey]; !ok {
			t.Errorf("message.node missing phase %s; ints=%v", phaseKey, sendSpan.Ints)
		}
	}
}

func TestWorkAgentAgySendEmitsNodeSpan(t *testing.T) {
	const (
		traceHex  = "4bf92f3577b34da6a3ce929d0e0e4736"
		parentHex = "00f067aa0ba902b7"
		tp        = "00-" + traceHex + "-" + parentHex + "-01"
	)
	run := telemetry.StartNode("v2.0.0", nil, t.Logf)
	if run == nil {
		t.Fatal("node relay telemetry did not start")
	}
	if _, err := telemetry.TakeRelayed(context.Background(), nil); err != nil {
		t.Fatal(err)
	}

	n, f, _ := herdrNode(t)
	f.reply("agent.prompt", map[string]any{"ok": true})
	f.reply("pane.read", map[string]any{"read": map[string]any{"text": "hello agy pane (alt+m to send immediately)\n"}})

	mgrSide, nodeSide := net.Pipe()
	defer mgrSide.Close()
	defer nodeSide.Close()
	mgr, nodePeer := rpc.New("mgr", mgrSide), rpc.New("node", nodeSide)
	nodePeer.AcceptTrace = true
	nodePeer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		a := host.Agent{PaneID: "w1:p1", Agent: agyAgent, AgentStatus: proto.StatusIdle}
		res, err, handled := n.workAgentCalls(ctx, method, "agy-pane-1", a, params, paneMessage{Text: "hello agy pane"})
		if !handled {
			t.Errorf("workAgentCalls did not handle %s", method)
		}
		return res, err
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = mgr.Serve(ctx, mgrSide) }()
	go func() { _ = nodePeer.Serve(ctx, nodeSide) }()

	var out json.RawMessage
	if err := mgr.Call(rpc.WithTrace(ctx, tp), "session.send", map[string]any{
		"session_id": "agy-pane-1", "text": "hello agy pane", "client_msg_id": "msg-agy-pane-1",
	}, &out); err != nil {
		t.Fatalf("workAgentCalls session.send failed: %v", err)
	}

	run.Stop()
	relayed, err := telemetry.TakeRelayed(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(relayed.Spans) != 1 || relayed.Spans[0].Name != "message.node" {
		t.Fatalf("got relayed spans %+v, want single message.node", relayed.Spans)
	}
	s := relayed.Spans[0]
	if string(s.TraceID) != traceHex || string(s.ParentID) != parentHex {
		t.Errorf("trace=%s parent=%s, want %s/%s", s.TraceID, s.ParentID, traceHex, parentHex)
	}
	if s.Strings["persona.node.route"] != "terminal" {
		t.Errorf("route = %q, want terminal", s.Strings["persona.node.route"])
	}
	for _, phaseKey := range []string{
		"persona.node.t.typing_locked",
		"persona.node.t.input_written",
		"persona.node.t.transcript_confirmed",
	} {
		if _, ok := s.Ints[phaseKey]; !ok {
			t.Errorf("message.node missing phase %s; ints=%v", phaseKey, s.Ints)
		}
	}
}
