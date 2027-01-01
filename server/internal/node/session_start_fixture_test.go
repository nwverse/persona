package node

import (
	"context"
	"encoding/json"
	"io"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// closeoutStartNode is a node whose hub answers agents.closeout.brief with answer(); asked counts the asks.
func closeoutStartNode(t *testing.T, answer func() (string, error)) (n *Node, asked *atomic.Int64) {
	t.Helper()
	return closeoutHookNode(t, func(method string, raw json.RawMessage) (any, error) {
		var p assistantwire.CloseoutBriefRequest
		if method != assistantwire.MethodCloseoutBrief || json.Unmarshal(raw, &p) != nil || p.SessionID == "" || p.Cwd != "/code/app" {
			t.Errorf("unexpected request %s %s", method, raw)
		}
		text, err := answer()
		return assistantwire.CloseoutBriefResponse{Context: text}, err
	})
}

func closeoutHookNode(t *testing.T, answer func(string, json.RawMessage) (any, error)) (n *Node, asked *atomic.Int64) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	n2hR, n2hW := io.Pipe()
	h2nR, h2nW := io.Pipe()
	t.Cleanup(func() { cancel(); n2hW.Close(); h2nW.Close(); n2hR.Close(); h2nR.Close() })
	n, _ = testNode(t)
	n.peer = rpc.New("n", n2hW)
	hub := rpc.New("h", h2nW)
	asked = &atomic.Int64{}
	hub.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		asked.Add(1)
		return answer(method, raw)
	}
	go hub.Serve(ctx, n2hR)
	go n.peer.Serve(ctx, h2nR)
	return n, asked
}

func startHook(sid string) hookwire.Input {
	return hookwire.Input{HookEventName: "SessionStart", SessionID: wireids.SessionID(sid), Cwd: "/code/app", Source: "startup"}
}
