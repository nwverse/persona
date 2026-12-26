// Package fakegateway is a local model gateway for tests: one address and key that answers both the Messages and the
// Responses protocol with a fixed reply, and records what it was asked. It runs no model.
//
//persona:layer testkit
package fakegateway

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
)

// The fixed replies, by protocol.
const (
	MessagesAnswer  = "pong from messages"
	ResponsesAnswer = "pong from responses"
)

// Call is one authorized request: its method and path, and the model it named.
type Call struct{ Path, Model string }

// Gateway is a running fake gateway.
type Gateway struct {
	URL   string
	mu    sync.Mutex
	calls []Call
}

// New starts a gateway that takes only key; it stops when the test ends.
func New(t testing.TB, key string) *Gateway {
	t.Helper()
	g := &Gateway{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { g.serve(w, r, key) }))
	t.Cleanup(srv.Close)
	g.URL = srv.URL
	return g
}

// Take returns the calls since the last Take.
func (g *Gateway) Take() []Call {
	g.mu.Lock()
	defer g.mu.Unlock()
	calls := slices.Clone(g.calls)
	g.calls = nil
	return calls
}

func (g *Gateway) serve(w http.ResponseWriter, r *http.Request, key string) {
	raw, _ := io.ReadAll(r.Body)
	var in struct {
		Model string `json:"model"`
	}
	_ = json.Unmarshal(raw, &in)
	if r.Header.Get("x-api-key") != key && r.Header.Get("Authorization") != "Bearer "+key {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	g.mu.Lock()
	g.calls = append(g.calls, Call{r.Method + " " + r.URL.Path, in.Model})
	g.mu.Unlock()
	event := func(name, data string) { fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data) }
	switch r.URL.Path {
	case "/v1/messages":
		w.Header().Set("Content-Type", "text/event-stream")
		event("message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"`+in.Model+`","content":[],"stop_reason":null,"usage":{"input_tokens":1,"output_tokens":1}}}`)
		event("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
		event("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"`+MessagesAnswer+`"}}`)
		event("content_block_stop", `{"type":"content_block_stop","index":0}`)
		event("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}`)
		event("message_stop", `{"type":"message_stop"}`)
	case "/v1/responses":
		w.Header().Set("Content-Type", "text/event-stream")
		item := `{"type":"message","id":"m1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"` + ResponsesAnswer + `","annotations":[]}]}`
		event("response.created", `{"type":"response.created","response":{"id":"r1"}}`)
		event("response.output_item.done", `{"type":"response.output_item.done","output_index":0,"item":`+item+`}`)
		event("response.completed", `{"type":"response.completed","response":{"id":"r1","output":[`+item+`],"usage":{"input_tokens":1,"output_tokens":3,"total_tokens":4}}}`)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}
