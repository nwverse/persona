package hub

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/rpc"
)

// restoreNode is a node that answers session.restore_model with answer/err and keeps every call it was sent.
type restoreNode struct {
	mu      sync.Mutex
	methods []string
	params  []string
	answer  any
	err     error
	hub     *Hub
}

func newRestoreNode(t *testing.T) *restoreNode {
	t.Helper()
	rn := &restoreNode{answer: map[string]any{"restore": "next_start", "restore_to": "configured-model", "closed": true}} // the node's real answer
	rn.hub = sessionTestHub(t, func(_ context.Context, method string, params json.RawMessage) (any, error) {
		rn.mu.Lock()
		defer rn.mu.Unlock()
		rn.methods = append(rn.methods, method)
		if method != "session.restore_model" {
			return map[string]any{}, nil
		}
		rn.params = append(rn.params, string(params))
		return rn.answer, rn.err
	})
	return rn
}

func (rn *restoreNode) post(role, sid, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/api/v1/sessions/m1/"+sid+"/restore-model", strings.NewReader(body))
	r.SetPathValue("mid", "m1")
	r.SetPathValue("sid", sid)
	r = r.WithContext(context.WithValue(r.Context(), principalKey{}, principal{Role: role, ID: "dev"}))
	w := httptest.NewRecorder()
	rn.hub.withMachine(rn.hub.restoreSessionModel)(w, r)
	return w
}

func (rn *restoreNode) calls() ([]string, []string) {
	rn.mu.Lock()
	defer rn.mu.Unlock()
	return append([]string(nil), rn.methods...), append([]string(nil), rn.params...)
}

func sessionTestHub(t *testing.T, request func(context.Context, string, json.RawMessage) (any, error)) *Hub {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	h2nR, h2nW := io.Pipe()
	n2hR, n2hW := io.Pipe()
	hubSide, nodeSide := rpc.New("h", h2nW), rpc.New("n", n2hW)
	nodeSide.OnRequest = request
	go func() { _ = hubSide.Serve(ctx, n2hR) }()
	go func() { _ = nodeSide.Serve(ctx, h2nR) }()
	t.Cleanup(func() { cancel(); _ = h2nW.Close(); _ = n2hW.Close() })
	h := &Hub{byID: map[string]*Machine{}, logger: log.New(io.Discard, "", 0)}
	m := newMachine(h, MachineConfig{ID: "m1", Name: "m1"})
	m.peer = hubSide
	h.byID["m1"] = m
	return h
}

// rewindNode is a node that answers session.rewind with answer/err and keeps what it was asked.
type rewindNode struct {
	mu     sync.Mutex
	params []string
	answer any
	err    error
	hub    *Hub
}

func newRewindNode(t *testing.T) *rewindNode {
	t.Helper()
	rn := &rewindNode{answer: map[string]any{"prompt": "x", "restore": "conversation", "code_restored": false, "input_cleared": true}}
	rn.hub = sessionTestHub(t, func(_ context.Context, method string, params json.RawMessage) (any, error) {
		rn.mu.Lock()
		defer rn.mu.Unlock()
		if method != "session.rewind" {
			return map[string]any{}, nil
		}
		rn.params = append(rn.params, string(params))
		return rn.answer, rn.err
	})
	return rn
}

func (rn *rewindNode) post(role, sid, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/api/v1/sessions/m1/"+sid+"/rewind", strings.NewReader(body))
	r.SetPathValue("mid", "m1")
	r.SetPathValue("sid", sid)
	r = r.WithContext(context.WithValue(r.Context(), principalKey{}, principal{Role: role, ID: "dev"}))
	w := httptest.NewRecorder()
	rn.hub.withMachine(rn.hub.rewindSession)(w, r)
	return w
}
