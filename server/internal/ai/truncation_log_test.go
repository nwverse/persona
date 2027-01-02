package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func captureLogs(t *testing.T) *[]string {
	t.Helper()
	var mu sync.Mutex
	var logs []string
	old := logf
	logf = func(format string, args ...any) {
		mu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		mu.Unlock()
	}
	t.Cleanup(func() { logf = old })
	return &logs
}

func TestJSONMaxNoThinkingWireFormat(t *testing.T) {
	t.Run("messages sends thinking disabled and preserves it across retry", func(t *testing.T) {
		var bodies []map[string]any
		calls := 0
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			bodies = append(bodies, body)
			calls++
			w.Header().Set("Content-Type", "application/json")
			if calls == 1 {
				fmt.Fprint(w, `{"model":"m-test","content":[{"type":"text","text":"{\"ok\":"}],"stop_reason":"max_tokens","usage":{"input_tokens":10,"output_tokens":100}}`)
				return
			}
			fmt.Fprint(w, `{"model":"m-test","content":[{"type":"text","text":"{\"ok\":true}"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":12}}`)
		}))
		defer s.Close()

		c := New(Config{API: "messages", BaseURL: s.URL, APIKey: "example-key", Model: "m-test"})
		var out struct {
			OK bool `json:"ok"`
		}
		if err := c.JSONMaxNoThinking(context.Background(), "sys", "usr", 100, &out); err != nil {
			t.Fatalf("JSONMaxNoThinking: %v", err)
		}
		if !out.OK {
			t.Fatalf("expected ok=true")
		}
		if len(bodies) != 2 {
			t.Fatalf("expected 2 attempts, got %d", len(bodies))
		}
		for i, b := range bodies {
			thinking, _ := b["thinking"].(map[string]any)
			if thinking == nil || thinking["type"] != "disabled" {
				t.Fatalf("attempt %d: thinking = %#v, want {type: disabled}", i+1, b["thinking"])
			}
		}
		if bodies[0]["max_tokens"] != float64(100) || bodies[1]["max_tokens"] != float64(200) {
			t.Fatalf("max_tokens progression = (%v, %v), want (100, 200)", bodies[0]["max_tokens"], bodies[1]["max_tokens"])
		}
	})

	t.Run("chat completions sends reasoning_effort none", func(t *testing.T) {
		var body map[string]any
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewDecoder(r.Body).Decode(&body)
			fmt.Fprint(w, "data: {\"model\":\"m-chat\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"{\\\"ok\\\":true}\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		}))
		defer s.Close()

		c := New(Config{API: "chat", BaseURL: s.URL, APIKey: "example-key", Model: "m-chat"})
		var out struct {
			OK bool `json:"ok"`
		}
		if err := c.JSONMaxNoThinking(context.Background(), "sys", "usr", 500, &out); err != nil {
			t.Fatalf("JSONMaxNoThinking: %v", err)
		}
		if body["reasoning_effort"] != "none" {
			t.Fatalf("reasoning_effort = %#v, want none", body["reasoning_effort"])
		}
	})
}

func TestTruncationLogBreakdownAndNoContentLeak(t *testing.T) {
	const (
		secretThink  = "SECRET_THINKING_PAYLOAD_XYZ"
		secretAnswer = "SECRET_ANSWER_PAYLOAD_ABC"
		secretPrompt = "SECRET_USER_PROMPT_999"
	)

	t.Run("messages stream estimates from block runes without logging content", func(t *testing.T) {
		logs := captureLogs(t)
		thinkingChunk := strings.Repeat(secretThink, 10) // 270 runes
		answerChunk := secretAnswer                      // 25 runes (plus 5 chars = 30 runes)
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"m-think\",\"usage\":{\"input_tokens\":100}}}\n\n")
			fmt.Fprintf(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n")
			fmt.Fprintf(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"thinking_delta\",\"thinking\":%q}}\n\n", thinkingChunk)
			fmt.Fprintf(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
			fmt.Fprintf(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":%q}}\n\n", "{\""+answerChunk+"\":1")
			fmt.Fprintf(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"max_tokens\"},\"usage\":{\"output_tokens\":1000}}\n\n")
			fmt.Fprintf(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
		}))
		defer s.Close()

		c := New(Config{API: "messages", BaseURL: s.URL, APIKey: "example-key", Model: "m-think"})
		reply, err := c.Chat(context.Background(), Request{System: secretPrompt, Messages: []Message{{Role: RoleUser, Content: secretPrompt}}, MaxTokens: 1000})
		if err != nil {
			t.Fatalf("Chat: %v", err)
		}
		if !reply.Truncated {
			t.Fatalf("expected Truncated=true")
		}
		joined := strings.Join(*logs, "\n")
		for _, want := range []string{
			"ai: reply truncated",
			"api=messages",
			"model=m-think",
			"max_tokens=1000",
			"output_tokens=1000",
			"thinking_tokens=900",
			"answer_tokens=100",
			"breakdown=blocks",
			"disable_thinking=false",
		} {
			if !strings.Contains(joined, want) {
				t.Errorf("log %q missing %q", joined, want)
			}
		}
		for _, secret := range []string{secretThink, secretAnswer, secretPrompt} {
			if strings.Contains(joined, secret) {
				t.Errorf("log leaked content %q: %s", secret, joined)
			}
		}
	})

	t.Run("messages whole prefers provider reasoning_tokens usage", func(t *testing.T) {
		logs := captureLogs(t)
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"model":"m-whole","content":[{"type":"thinking","thinking":%q},{"type":"text","text":%q}],"stop_reason":"max_tokens","usage":{"input_tokens":50,"output_tokens":1200,"reasoning_tokens":1050}}`, secretThink, secretAnswer)
		}))
		defer s.Close()

		c := New(Config{API: "messages", BaseURL: s.URL, APIKey: "example-key", Model: "m-whole"})
		if _, err := c.Chat(context.Background(), Request{Messages: []Message{{Role: RoleUser, Content: secretPrompt}}, MaxTokens: 1200}); err != nil {
			t.Fatalf("Chat: %v", err)
		}
		joined := strings.Join(*logs, "\n")
		for _, want := range []string{"output_tokens=1200", "thinking_tokens=1050", "answer_tokens=150", "breakdown=usage"} {
			if !strings.Contains(joined, want) {
				t.Errorf("log %q missing %q", joined, want)
			}
		}
		for _, secret := range []string{secretThink, secretAnswer, secretPrompt} {
			if strings.Contains(joined, secret) {
				t.Errorf("log leaked content %q", secret)
			}
		}
	})

	t.Run("chat completions logs completion_tokens_details reasoning_tokens", func(t *testing.T) {
		logs := captureLogs(t)
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, "data: {\"model\":\"m-chat\",\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":%q,\"content\":%q},\"finish_reason\":\"length\"}]}\n\n", secretThink, secretAnswer)
			fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":20,\"completion_tokens\":800,\"completion_tokens_details\":{\"reasoning_tokens\":720}}}\n\ndata: [DONE]\n\n")
		}))
		defer s.Close()

		c := New(Config{API: "chat", BaseURL: s.URL, APIKey: "example-key", Model: "m-chat"})
		if _, err := c.Chat(context.Background(), Request{Messages: []Message{{Role: RoleUser, Content: secretPrompt}}, MaxTokens: 800}); err != nil {
			t.Fatalf("Chat: %v", err)
		}
		joined := strings.Join(*logs, "\n")
		for _, want := range []string{"api=chat", "output_tokens=800", "thinking_tokens=720", "answer_tokens=80", "breakdown=usage"} {
			if !strings.Contains(joined, want) {
				t.Errorf("log %q missing %q", joined, want)
			}
		}
		for _, secret := range []string{secretThink, secretAnswer, secretPrompt} {
			if strings.Contains(joined, secret) {
				t.Errorf("log leaked content %q", secret)
			}
		}
	})

	t.Run("responses incomplete max_output_tokens logs breakdown without changing error", func(t *testing.T) {
		logs := captureLogs(t)
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, "data: {\"type\":\"response.reasoning_text.delta\",\"delta\":%q}\n\n", secretThink)
			fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":%q}\n\n", secretAnswer)
			fmt.Fprint(w, "data: {\"type\":\"response.incomplete\",\"response\":{\"model\":\"m-resp\",\"incomplete_details\":{\"reason\":\"max_output_tokens\"},\"usage\":{\"input_tokens\":30,\"output_tokens\":500,\"output_tokens_details\":{\"reasoning_tokens\":440}}}}\n\n")
		}))
		defer s.Close()

		c := New(Config{API: "responses", BaseURL: s.URL, APIKey: "example-key", Model: "m-resp"})
		_, err := c.Chat(context.Background(), Request{Messages: []Message{{Role: RoleUser, Content: secretPrompt}}, MaxTokens: 500, BoundOutput: true})
		if err == nil || errors.Is(err, ErrRefused) {
			t.Fatalf("expected non-refusal error for response.incomplete, got %v", err)
		}
		joined := strings.Join(*logs, "\n")
		for _, want := range []string{"api=responses", "output_tokens=500", "thinking_tokens=440", "answer_tokens=60", "breakdown=usage"} {
			if !strings.Contains(joined, want) {
				t.Errorf("log %q missing %q", joined, want)
			}
		}
		for _, secret := range []string{secretThink, secretAnswer, secretPrompt} {
			if strings.Contains(joined, secret) {
				t.Errorf("log leaked content %q", secret)
			}
		}
	})

	t.Run("gemini MAX_TOKENS logs thoughtsTokenCount without leaking thought text", func(t *testing.T) {
		logs := captureLogs(t)
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"modelVersion":"m-gem","candidates":[{"finishReason":"MAX_TOKENS","content":{"parts":[{"text":%q,"thought":true},{"text":%q}]}}],"usageMetadata":{"promptTokenCount":50,"candidatesTokenCount":90,"thoughtsTokenCount":910,"totalTokenCount":1050}}`, secretThink, secretAnswer)
		}))
		defer s.Close()

		c := New(Config{API: "gemini", BaseURL: s.URL, APIKey: "example-key", Model: "m-gem"})
		reply, err := c.Chat(context.Background(), Request{Messages: []Message{{Role: RoleUser, Content: secretPrompt}}, MaxTokens: 1000})
		if err != nil {
			t.Fatalf("Chat: %v", err)
		}
		if reply.Text != secretAnswer {
			t.Fatalf("reply.Text = %q, want %q (thought part must be excluded)", reply.Text, secretAnswer)
		}
		joined := strings.Join(*logs, "\n")
		for _, want := range []string{"api=gemini", "thinking_tokens=910", "answer_tokens=90", "breakdown=usage"} {
			if !strings.Contains(joined, want) {
				t.Errorf("log %q missing %q", joined, want)
			}
		}
		for _, secret := range []string{secretThink, secretAnswer, secretPrompt} {
			if strings.Contains(joined, secret) {
				t.Errorf("log leaked content %q", secret)
			}
		}
	})

	t.Run("non-truncated reply logs nothing", func(t *testing.T) {
		logs := captureLogs(t)
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"model":"m-ok","content":[{"type":"text","text":"done"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":5}}`)
		}))
		defer s.Close()

		c := New(Config{API: "messages", BaseURL: s.URL, APIKey: "example-key", Model: "m-ok"})
		if _, err := c.Chat(context.Background(), Request{Messages: []Message{{Role: RoleUser, Content: "hi"}}, MaxTokens: 100}); err != nil {
			t.Fatalf("Chat: %v", err)
		}
		if len(*logs) != 0 {
			t.Fatalf("expected no truncation log, got %v", *logs)
		}
	})
}

func TestJSONRequestSurfacesUnmarshalErrorsAfterTolerantExtraction(t *testing.T) {
	t.Run("type error after tolerant extraction is not masked as ErrUnterminated", func(t *testing.T) {
		logs := captureLogs(t)
		raw := `{"summary":"fix "foo{" bug","count":"not-an-int"}`
		if _, err := FirstObject(raw); !errors.Is(err, ErrUnterminated) {
			t.Fatalf("fixture precondition: FirstObject = %v, want ErrUnterminated", err)
		}
		if _, err := tolerantFirstObject(raw); err != nil {
			t.Fatalf("fixture precondition: tolerantFirstObject = %v, want nil", err)
		}
		calls := 0
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"model":       "m-type",
				"stop_reason": "end_turn",
				"content":     []any{map[string]any{"type": "text", "text": raw}},
				"usage":       map[string]any{"input_tokens": 10, "output_tokens": 25},
			})
		}))
		defer s.Close()

		c := New(Config{API: "messages", BaseURL: s.URL, APIKey: "example-key", Model: "m-type"})
		var out struct {
			Summary string `json:"summary"`
			Count   int    `json:"count"`
		}
		err := c.JSONMax(context.Background(), "sys", "usr", 256, &out)
		if err == nil {
			t.Fatal("expected unmarshal error, got nil")
		}
		if errors.Is(err, ErrUnterminated) {
			t.Fatalf("err = %v, must not mask unmarshal error as ErrUnterminated", err)
		}
		var typeErr *json.UnmarshalTypeError
		if !errors.As(err, &typeErr) {
			t.Fatalf("err = %T (%v), want *json.UnmarshalTypeError", err, err)
		}
		if calls != 1 {
			t.Fatalf("calls = %d, want 1", calls)
		}
		if len(*logs) != 0 {
			t.Fatalf("expected no unterminated diagnostic log when tolerant extraction succeeded, got %v", *logs)
		}
	})

	t.Run("syntax error after tolerant extraction is not masked as ErrUnterminated", func(t *testing.T) {
		logs := captureLogs(t)
		raw := `{"summary":"fix "foo{" bug",}`
		if _, err := FirstObject(raw); !errors.Is(err, ErrUnterminated) {
			t.Fatalf("fixture precondition: FirstObject = %v, want ErrUnterminated", err)
		}
		if _, err := tolerantFirstObject(raw); err != nil {
			t.Fatalf("fixture precondition: tolerantFirstObject = %v, want nil", err)
		}
		calls := 0
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"model":       "m-syntax",
				"stop_reason": "end_turn",
				"content":     []any{map[string]any{"type": "text", "text": raw}},
				"usage":       map[string]any{"input_tokens": 10, "output_tokens": 20},
			})
		}))
		defer s.Close()

		c := New(Config{API: "messages", BaseURL: s.URL, APIKey: "example-key", Model: "m-syntax"})
		var out struct {
			Summary string `json:"summary"`
		}
		err := c.JSONMax(context.Background(), "sys", "usr", 256, &out)
		if err == nil {
			t.Fatal("expected syntax error, got nil")
		}
		if errors.Is(err, ErrUnterminated) {
			t.Fatalf("err = %v, must not mask syntax error as ErrUnterminated", err)
		}
		var syntaxErr *json.SyntaxError
		if !errors.As(err, &syntaxErr) {
			t.Fatalf("err = %T (%v), want *json.SyntaxError", err, err)
		}
		if calls != 1 {
			t.Fatalf("calls = %d, want 1", calls)
		}
		if len(*logs) != 0 {
			t.Fatalf("expected no unterminated diagnostic log when tolerant extraction succeeded, got %v", *logs)
		}
	})
}

func TestJSONRequestUnterminatedDiagnosticsAndNoContentLeak(t *testing.T) {
	const (
		secretPrompt = "SECRET_PROMPT_SENTINEL_111"
		secretKey    = "secret_field_key_222"
		secretVal    = "SECRET_REPLY_VALUE_333"
		secretPrefix = "SECRET_PREFIX_TEXT_444"
	)

	t.Run("non-truncated unterminated inside string emits structural diagnostics without leaking content", func(t *testing.T) {
		logs := captureLogs(t)
		replyText := `{"` + secretKey + `":"` + secretVal
		calls := 0
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"model":       "m-unterm",
				"stop_reason": "end_turn",
				"content":     []any{map[string]any{"type": "text", "text": replyText}},
				"usage":       map[string]any{"input_tokens": 40, "output_tokens": 321},
			})
		}))
		defer s.Close()

		c := New(Config{API: "messages", BaseURL: s.URL, APIKey: "example-key", Model: "m-unterm"})
		var out map[string]any
		err := c.JSONRequest(context.Background(), Request{
			System:          secretPrompt,
			Messages:        []Message{{Role: RoleUser, Content: secretPrompt}},
			MaxTokens:       1000,
			DisableThinking: true,
		}, &out)
		if !errors.Is(err, ErrUnterminated) || errors.Is(err, ErrTruncated) {
			t.Fatalf("err = %v, want ErrUnterminated (not ErrTruncated)", err)
		}
		if calls != 1 {
			t.Fatalf("calls = %d, want 1", calls)
		}
		if len(*logs) != 1 {
			t.Fatalf("expected 1 diagnostic log, got %d: %v", len(*logs), *logs)
		}
		joined := strings.Join(*logs, "\n")
		for _, want := range []string{
			"ai: unterminated json reply",
			"api=messages",
			"model=m-unterm",
			"max_tokens=1000",
			"output_tokens=321",
			fmt.Sprintf("text_bytes=%d", len(replyText)),
			"first_brace_offset=0",
			"max_depth=1",
			"end_depth=1",
			"in_string=true",
			"quote_count=3",
			"disable_thinking=true",
		} {
			if !strings.Contains(joined, want) {
				t.Errorf("log %q missing %q", joined, want)
			}
		}
		for _, secret := range []string{secretPrompt, secretKey, secretVal, secretPrefix} {
			if strings.Contains(joined, secret) {
				t.Errorf("log leaked content %q: %s", secret, joined)
			}
		}
	})

	t.Run("nested non-truncated unterminated through resolved client logs resolved api and preserves OnConfig", func(t *testing.T) {
		logs := captureLogs(t)
		replyText := secretPrefix + "\n" + `{"` + secretKey + `":{"nested":"` + secretVal + `"}`
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			chunk, _ := json.Marshal(map[string]any{
				"model": "m-chat-nested",
				"choices": []any{map[string]any{
					"index":         0,
					"delta":         map[string]any{"content": replyText},
					"finish_reason": "stop",
				}},
			})
			fmt.Fprintf(w, "data: %s\n\n", chunk)
			fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":15,\"completion_tokens\":88}}\n\ndata: [DONE]\n\n")
		}))
		defer s.Close()

		resolved := NewResolved(func(context.Context) (*Client, error) {
			return New(Config{API: "chat", BaseURL: s.URL, APIKey: "example-key", Model: "m-chat-nested"}), nil
		})
		var observedAPI string
		var out map[string]any
		err := resolved.JSONRequest(context.Background(), Request{
			System:    secretPrompt,
			Messages:  []Message{{Role: RoleUser, Content: secretPrompt}},
			MaxTokens: 512,
			OnConfig: func(cfg Config) {
				observedAPI = cfg.API
			},
		}, &out)
		if !errors.Is(err, ErrUnterminated) {
			t.Fatalf("err = %v, want ErrUnterminated", err)
		}
		if observedAPI != "chat" {
			t.Fatalf("caller OnConfig observed API = %q, want chat", observedAPI)
		}
		joined := strings.Join(*logs, "\n")
		for _, want := range []string{
			"ai: unterminated json reply",
			"api=chat",
			"model=m-chat-nested",
			"max_tokens=512",
			"output_tokens=88",
			fmt.Sprintf("text_bytes=%d", len(replyText)),
			fmt.Sprintf("first_brace_offset=%d", len(secretPrefix)+1),
			"max_depth=2",
			"end_depth=1",
			"in_string=false",
			"quote_count=6",
			"disable_thinking=false",
		} {
			if !strings.Contains(joined, want) {
				t.Errorf("log %q missing %q", joined, want)
			}
		}
		for _, secret := range []string{secretPrompt, secretKey, secretVal, secretPrefix} {
			if strings.Contains(joined, secret) {
				t.Errorf("log leaked content %q: %s", secret, joined)
			}
		}
	})

	t.Run("truncated unterminated reply keeps doubled retry and ErrTruncated without unterminated diagnostic log", func(t *testing.T) {
		logs := captureLogs(t)
		replyText := `{"` + secretKey + `":"` + secretVal
		var maxTokensSeen []int
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				MaxTokens int `json:"max_tokens"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			maxTokensSeen = append(maxTokensSeen, body.MaxTokens)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"model":       "m-trunc",
				"stop_reason": "max_tokens",
				"content":     []any{map[string]any{"type": "text", "text": replyText}},
				"usage":       map[string]any{"input_tokens": 10, "output_tokens": body.MaxTokens},
			})
		}))
		defer s.Close()

		c := New(Config{API: "messages", BaseURL: s.URL, APIKey: "example-key", Model: "m-trunc"})
		var out map[string]any
		err := c.JSONMax(context.Background(), secretPrompt, secretPrompt, 100, &out)
		if !errors.Is(err, ErrTruncated) || errors.Is(err, ErrUnterminated) || !strings.Contains(err.Error(), "max_tokens 200") {
			t.Fatalf("err = %v, want ErrTruncated (max_tokens 200)", err)
		}
		if !equalInts(maxTokensSeen, []int{100, 200}) {
			t.Fatalf("max_tokens progression = %v, want [100 200]", maxTokensSeen)
		}
		joined := strings.Join(*logs, "\n")
		if !strings.Contains(joined, "ai: reply truncated") {
			t.Errorf("expected truncation log, got %q", joined)
		}
		if strings.Contains(joined, "ai: unterminated json reply") {
			t.Errorf("truncated reply must not emit non-truncated unterminated log: %q", joined)
		}
		for _, secret := range []string{secretPrompt, secretKey, secretVal, secretPrefix} {
			if strings.Contains(joined, secret) {
				t.Errorf("log leaked content %q: %s", secret, joined)
			}
		}
	})
}

func TestAnalyzeUnterminatedJSON(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want unterminatedJSONStats
	}{
		{
			name: "no opening brace",
			in:   "plain text only",
			want: unterminatedJSONStats{textBytes: 15, firstBraceOffset: -1},
		},
		{
			name: "escaped quote inside unterminated string does not flip parity",
			in:   `{"s":"escaped \" quote`,
			want: unterminatedJSONStats{
				textBytes:        22,
				firstBraceOffset: 0,
				maxDepth:         1,
				endDepth:         1,
				inString:         true,
				quoteCount:       3,
			},
		},
		{
			name: "nested object missing outer brace",
			in:   "```json\n{\"a\":{\"b\":1}",
			want: unterminatedJSONStats{
				textBytes:        20,
				firstBraceOffset: 8,
				maxDepth:         2,
				endDepth:         1,
				inString:         false,
				quoteCount:       4,
			},
		},
		{
			name: "balanced object stops at outer close",
			in:   `{"a":1} {"b":2`,
			want: unterminatedJSONStats{
				textBytes:        14,
				firstBraceOffset: 0,
				maxDepth:         1,
				endDepth:         0,
				inString:         false,
				quoteCount:       2,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := analyzeUnterminatedJSON(tc.in)
			if got != tc.want {
				t.Fatalf("analyzeUnterminatedJSON(%q) = %+v, want %+v", tc.in, got, tc.want)
			}
		})
	}
}
