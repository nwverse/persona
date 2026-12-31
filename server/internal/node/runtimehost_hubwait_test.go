//go:build !node_shard || node_runtime

package node

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Pure HubGate, AwaitHub, and MCPOpID whitebox tests moved to
// server/internal/node/agentexec/runtimereg/hubwait_test.go. The two tests
// below stay in the root package because they exercise RuntimeHost + mcp.call
// over real sockets and hub attachments.

// A runtime's tool call made while the hub is switching (its connection ended moments ago) waits for the next
// connection and goes out on it with its operation id, instead of failing with "Persona hub is not connected".
func TestRuntimeToolCallWaitsForTheNextHubConnection(t *testing.T) {
	rh := sharedHost(t)
	rt := dialRuntimeAt(t, rh.path, dshHello())
	a, _ := runtimeNodeOn(t, rh)
	detachTestHub(rh, a) // the hub went away: a planned restart

	type answer struct {
		res proto.ToolResult
		err error
	}
	done := make(chan answer, 1)
	go func() {
		var res proto.ToolResult
		err := rt.peer.Call(context.Background(), "mcp.call",
			map[string]any{"name": "phone_contacts", "args": map[string]any{}, "op_id": "switch-call-1"}, &res)
		done <- answer{res, err}
	}()
	select {
	case got := <-done:
		t.Fatalf("the call ended while the hub was switching: %+v", got)
	case <-time.After(300 * time.Millisecond):
	}

	tap := &syncBuffer{}
	_, hub := runtimeNodeTapped(t, rh, tap) // the next hub connection
	calls := assistantHub(hub)
	select {
	case got := <-done:
		if got.err == nil && got.res.IsError && strings.Contains(toolText(got.res), "not connected") {
			t.Fatalf("the call failed instead of waiting: %+v", got.res)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the call is still waiting after the hub came back")
	}
	waitFor(t, "the call reached the next hub with its id", func() bool {
		return strings.Contains(tap.String(), `"op_id":"switch-call-1"`)
	})

	// A call while connected carries an id as well; one is made when the runtime sends none.
	var res proto.ToolResult
	if err := rt.peer.Call(context.Background(), "mcp.call", map[string]any{"name": "phone_contacts", "args": map[string]any{}}, &res); err != nil {
		t.Fatal(err)
	}
	calls.mu.Lock()
	last := calls.calls[len(calls.calls)-1]
	calls.mu.Unlock()
	var p struct {
		OpID string `json:"op_id"`
	}
	if err := json.Unmarshal(last, &p); err != nil || len(p.OpID) != 36 {
		t.Fatalf("a call without an id reached the hub as %s", last)
	}
}

// A hub gone for longer than the window fails the call at once, as before.
func TestRuntimeToolCallFailsAtOnceAfterTheWindow(t *testing.T) {
	rh := sharedHost(t)
	rh.mu.Lock()
	rh.hubGate.SetWindow(50 * time.Millisecond)
	rh.mu.Unlock()
	rt := dialRuntimeAt(t, rh.path, dshHello())
	a, _ := runtimeNodeOn(t, rh)
	detachTestHub(rh, a)
	rh.mu.Lock()
	rh.hubGate.Up()
	rh.hubGate.Down(time.Now().Add(-time.Second)) // gone for longer than the window
	rh.mu.Unlock()
	start := time.Now()
	var res proto.ToolResult
	if err := rt.peer.Call(context.Background(), "mcp.call", map[string]any{"name": "phone_contacts", "args": map[string]any{}}, &res); err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(toolText(res), "not connected") || time.Since(start) > time.Second {
		t.Fatalf("after the window: %+v in %s, want \"not connected\" at once", res, time.Since(start))
	}
}

// toolText is a tool result's text.
func toolText(r proto.ToolResult) string {
	var b strings.Builder
	for _, c := range r.Content {
		b.WriteString(c.Text)
	}
	return b.String()
}
