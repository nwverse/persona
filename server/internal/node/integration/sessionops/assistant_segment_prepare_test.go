package sessionops_test

import (
	"encoding/json"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agytest"
	"github.com/nwverse/persona/server/internal/proto"
	"os"
	"sync"
	"testing"
)

func segmentNode(t *testing.T) *testNode {
	n := startNode(t, nil)
	n.configure()
	return n
}
func segmentPlugin(id string, policy bool, row proto.Session) plugin {
	return plugin{id: id, caps: map[string]bool{"assistant": true, "start": true, "send": true, "supervision_policy": policy},
		answer: func(_ *pluginConn, method string, _ json.RawMessage) (any, error) {
			if method == "session.start" {
				return map[string]any{"session": row}, nil
			}
			return map[string]bool{"ok": true}, nil
		}}
}

func (h *pluginConn) segmentRequests(method string) []json.RawMessage {
	var requests []json.RawMessage
	for _, msg := range h.asked(method) {
		requests = append(requests, json.RawMessage(msg))
	}
	return requests
}

// A local process admitted by the runtime host can prepare an empty workspace.
// Announcing the same launcher from an ordinary connection is insufficient.
func TestWorkspaceAgyEmptyPreparation(t *testing.T) {
	n := segmentNode(t)
	p := segmentPlugin("agy", true, proto.Session{})
	h := n.connect(p)
	var mu sync.Mutex
	var answer func(string, json.RawMessage) (any, error)
	agytest.CheckWorkspace(t, os.Getenv("HOME"),
		func(method string) []json.RawMessage { return h.segmentRequests(method) },
		func(method string, params any) (json.RawMessage, error) { return nodeCall(t, n, method, params) },
		func() {
			connect := builtin(t)
			installAgy(t)
			n.restart(func(map[string]any) {})
			n.configure()
			p.answer = func(_ *pluginConn, method string, raw json.RawMessage) (any, error) {
				mu.Lock()
				fn := answer
				mu.Unlock()
				if fn == nil {
					return map[string]bool{"ok": true}, nil
				}
				return fn(method, raw)
			}
			h, _ = connect(n, p)
		}, func(fn func(string, json.RawMessage) (any, error)) {
			mu.Lock()
			answer = fn
			mu.Unlock()
		})
}
