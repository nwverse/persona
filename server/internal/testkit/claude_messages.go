package testkit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// ClaudeStandIn is a stand-in Anthropic Messages API: each turn is answered with one sentence, Claude Code's
// prompt-suggestion request (its last message starts "[SUGGESTION MODE") with suggestion. turns counts the turns.
type ClaudeStandIn struct {
	*httptest.Server
	mu    sync.Mutex
	turns int
}

// NewClaudeStandIn starts the local API and closes it at test cleanup.
func NewClaudeStandIn(t *testing.T, suggestion string) *ClaudeStandIn {
	t.Helper()
	s := &ClaudeStandIn{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/count_tokens"):
			_, _ = w.Write([]byte(`{"input_tokens":12}`))
			return
		case !strings.HasSuffix(r.URL.Path, "/v1/messages"):
			_, _ = w.Write([]byte(`{}`))
			return
		}
		var body struct {
			Model    string `json:"model"`
			Stream   bool   `json:"stream"`
			Messages []struct {
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		text := "Hello there, all done."
		if n := len(body.Messages); n > 0 && bytes.Contains(body.Messages[n-1].Content, []byte("[SUGGESTION MODE")) {
			text = suggestion
		} else {
			s.mu.Lock()
			s.turns++
			s.mu.Unlock()
		}
		usage := map[string]any{"input_tokens": 12, "output_tokens": 6, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0}
		msg := map[string]any{"id": "msg_standin", "type": "message", "role": "assistant", "model": body.Model,
			"stop_reason": nil, "stop_sequence": nil, "usage": usage, "content": []any{}}
		if !body.Stream {
			msg["content"], msg["stop_reason"] = []any{map[string]any{"type": "text", "text": text}}, "end_turn"
			_ = json.NewEncoder(w).Encode(msg)
			return
		}
		w.Header().Set("content-type", "text/event-stream")
		event := func(name string, data any) {
			b, _ := json.Marshal(data)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, b)
		}
		event("message_start", map[string]any{"type": "message_start", "message": msg})
		event("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
		event("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": text}})
		event("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
		event("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 6}})
		event("message_stop", map[string]any{"type": "message_stop"})
	}))
	t.Cleanup(s.Close)
	return s
}

// TurnCount excludes requests for prompt suggestions.
func (s *ClaudeStandIn) TurnCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.turns
}
