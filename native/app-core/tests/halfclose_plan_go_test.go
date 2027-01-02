// Local test overlay in the hub package. Only the reference side uses loopback sockets.
package hub

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

type replayPortFrame struct{ Kind, Payload string }

type replayPortResult struct {
	Abort bool   `json:"abort"`
	EOF   bool   `json:"eof_delivered"`
	Data  string `json:"data"`
}

// Drive the actual single reader, including the reader that takes over after EOF. Every
// generated stream ends in a text frame or in one message after an acknowledged EOF.
func replayPortSequences(t *testing.T, streams [][]replayPortFrame) []replayPortResult {
	t.Helper()
	results := make(chan replayPortResult, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{portHalfCloseSubprotocol}})
		if err != nil {
			t.Error(err)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		conn := newWSHalfCloseConn(ctx, ws, cancel, nil)
		defer conn.Close()
		data, err := io.ReadAll(conn)
		if err == nil {
			if err := conn.CloseWrite(); err != nil {
				t.Error(err)
			}
			conn.wait()
		}
		conn.mu.Lock()
		out := replayPortResult{conn.violated, conn.readEOF, string(data)}
		conn.mu.Unlock()
		if ctx.Err() != nil || err != nil && !out.Abort {
			t.Errorf("unexpected transport error: read=%v context=%v", err, ctx.Err())
		}
		results <- out
	}))
	defer server.Close()
	play := func(frames []replayPortFrame) replayPortResult {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), &websocket.DialOptions{Subprotocols: []string{portHalfCloseSubprotocol}})
		if err != nil {
			t.Fatal(err)
		}
		defer ws.CloseNow()
		for i, frame := range frames {
			kind := websocket.MessageBinary
			if frame.Kind == "text" {
				kind = websocket.MessageText
			}
			if err := ws.Write(ctx, kind, []byte(frame.Payload)); err != nil {
				t.Fatal(err)
			}
			if kind == websocket.MessageText {
				// The acknowledgement fences a post-EOF violation against the initial read.
				typ, b, err := ws.Read(ctx)
				if err != nil {
					if i+1 != len(frames) {
						t.Fatal("peer closed before the final frame")
					}
					break
				}
				if typ != websocket.MessageText || string(b) != portHalfCloseEOFMessage {
					t.Fatalf("unexpected reply %q", b)
				}
				if i+1 == len(frames) {
					if err := ws.Close(websocket.StatusNormalClosure, ""); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
		select {
		case out := <-results:
			return out
		case <-ctx.Done():
			t.Fatal(ctx.Err())
			return replayPortResult{}
		}
	}
	out := make([]replayPortResult, len(streams))
	for i, frames := range streams {
		out[i] = play(frames)
	}
	return out
}

type replayPlanCall struct {
	ID      string `json:"tool_use_id"`
	Tool    string
	Input   json.RawMessage
	Result  json.RawMessage
	IsError bool `json:"is_error"`
}

// The paired replay format has one failure bit. Claude carries it on tool_result;
// Codex carries it on the output object, never alongside function_call_output.
// Preserve a conflicting acknowledgement so the real reader must check success.
func (c replayPlanCall) codexOutput() any {
	if !c.IsError {
		return c.Result
	}
	var content string
	if json.Unmarshal(c.Result, &content) != nil {
		var out struct{ Content string }
		_ = json.Unmarshal(c.Result, &out)
		content = out.Content
	}
	return map[string]any{"content": content, "success": false}
}

// Format calls as transcript lines. ParseLine performs the pairing, success checks, input
// clipping, updates and counting; the overlay never constructs a snapshot or infers a status.
func replayPlanStream(t *testing.T, calls []replayPlanCall) []*proto.PlanSnapshot {
	t.Helper()
	var meta transcript.Meta
	seq := 0
	feed := func(line any) []proto.Item {
		seq++
		data, err := json.Marshal(line)
		if err != nil {
			t.Fatal(err)
		}
		return transcript.ParseLine(seq, data, &meta)
	}
	claude := func(role string, block any) []proto.Item {
		return feed(map[string]any{"type": role, "message": map[string]any{"role": role, "content": []any{block}}})
	}
	codex := func(payload any) []proto.Item {
		return feed(map[string]any{"type": "response_item", "payload": payload})
	}
	out := make([]*proto.PlanSnapshot, len(calls))
	for i, c := range calls {
		var items []proto.Item
		answered := len(c.Result) != 0 && string(c.Result) != "null"
		switch c.Tool {
		case "update_plan", "functions.update_plan":
			codex(map[string]any{"type": "function_call", "name": c.Tool, "call_id": c.ID, "arguments": string(c.Input)})
			if answered {
				items = codex(map[string]any{"type": "function_call_output", "call_id": c.ID, "output": c.codexOutput()})
			}
		default:
			claude("assistant", map[string]any{"type": "tool_use", "id": c.ID, "name": c.Tool, "input": c.Input})
			if answered {
				items = claude("user", map[string]any{"type": "tool_result", "tool_use_id": c.ID, "is_error": c.IsError, "content": c.Result})
			}
		}
		for _, item := range items {
			if item.Kind == proto.KindToolResult && item.ToolUseID == c.ID {
				out[i] = item.PlanSnapshot
			}
		}
	}
	return out
}

func TestNativeHalfclosePlan(t *testing.T) {
	dir := os.Getenv("PERSONA_REPLAY_DIR")
	if dir == "" {
		t.Fatal("missing synthetic input directory")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "requests.json"))
	if err != nil {
		t.Fatal(err)
	}
	var requests struct {
		Controls  []string
		Sequences [][]replayPortFrame
		Plans     [][]replayPlanCall
		RawPlans  []string
	}
	if err := json.Unmarshal(raw, &requests); err != nil {
		t.Fatal(err)
	}
	var results struct {
		Controls  []bool
		Sequences []replayPortResult
		Plans     [][]*proto.PlanSnapshot
		RawPlans  [][]*proto.PlanSnapshot
	}
	for _, control := range requests.Controls {
		results.Controls = append(results.Controls, readPortControlEOF(strings.NewReader(control)) == nil)
	}
	results.Sequences = replayPortSequences(t, requests.Sequences)
	for _, stream := range requests.Plans {
		results.Plans = append(results.Plans, replayPlanStream(t, stream))
	}
	// Keep each call's input as RawMessage so the Codex reader sees repeated plan keys.
	for _, text := range requests.RawPlans {
		var stream struct{ Calls []replayPlanCall }
		if err := json.Unmarshal([]byte(text), &stream); err != nil {
			t.Fatal(err)
		}
		results.RawPlans = append(results.RawPlans, replayPlanStream(t, stream.Calls))
	}
	encoded, err := json.Marshal(results)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "results.json"), encoded, 0o600); err != nil {
		t.Fatal(err)
	}
}
