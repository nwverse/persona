package runtimehost

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A hub gone for longer than the window fails the call at once, as before.
func TestRuntimeToolCallFailsAtOnceAfterTheWindow(t *testing.T) {
	rh := testRuntimeHost(t, "test", "")
	rh.mu.Lock()
	rh.hubGate.SetWindow(50 * time.Millisecond)
	rh.mu.Unlock()
	server, client := net.Pipe()
	defer client.Close()
	go rh.serveConn(t.Context(), server, "")
	peer := rpc.New("test", client)
	go peer.Serve(t.Context(), client)
	if err := peer.Call(t.Context(), "runtime.hello", map[string]any{"runtime": "dsh"}, nil); err != nil {
		t.Fatal(err)
	}
	a := testHub("")
	rh.Attach(a, nil)
	a.link.Load().Detach()
	rh.mu.Lock()
	rh.hubGate.Up()
	rh.hubGate.Down(time.Now().Add(-time.Second)) // gone for longer than the window
	rh.mu.Unlock()
	start := time.Now()
	var res proto.ToolResult
	if err := peer.Call(context.Background(), "mcp.call", map[string]any{"name": "phone_contacts", "args": map[string]any{}}, &res); err != nil {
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
