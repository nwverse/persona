package sessionops_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

func mcpRelay(t *testing.T, n *testNode) func(map[string]any) map[string]any {
	var mu sync.Mutex
	var relayed []map[string]any
	n.setOnRequest(func(_ context.Context, method string, params json.RawMessage) (any, bool, error) {
		var p map[string]any
		_ = json.Unmarshal(params, &p)
		mu.Lock()
		defer mu.Unlock()
		switch method {
		case "mcp.tools":
			relayed = append(relayed, p)
			return map[string]any{"tools": []proto.Tool{}}, true, nil
		case "mcp.call":
			relayed = append(relayed, p)
			return proto.TextResult("ok", false), true, nil
		}
		return nil, false, nil
	})
	send := func(req map[string]any) (line string, asked []map[string]any) {
		t.Helper()
		mu.Lock()
		before := len(relayed)
		mu.Unlock()
		c, err := net.Dial("unix", filepath.Join(filepath.Dir(n.socket), "hook.sock"))
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		b, _ := json.Marshal(req)
		_, _ = c.Write(append(b, '\n'))
		raw, err := bufio.NewReader(c).ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		return string(raw), slices.Clone(relayed[before:])
	}
	return func(req map[string]any) map[string]any {
		t.Helper()
		_, asked := send(req)
		if len(asked) != 1 {
			t.Fatalf("%v: the hub was asked %d times", req, len(asked))
		}
		return asked[0]
	}
}

func TestMCPToolsForwardsToolSet(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	ask := mcpRelay(t, n)
	req := mcpTools(false, "sess-round")
	req["tool_set"] = nodeassistant.W123RoundToolSet
	if got := ask(req); got["tool_set"] != nodeassistant.W123RoundToolSet {
		t.Fatalf("relayed %v, want tool_set %q", got, nodeassistant.W123RoundToolSet)
	}
	// Any other process asks for none, and none is passed on: the whole list.
	if got := ask(mcpTools(false, "sess-other")); got["tool_set"] != "" && got["tool_set"] != nil {
		t.Fatalf("relayed %v, want no tool set", got)
	}
}
