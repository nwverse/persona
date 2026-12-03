package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestMessagesApplyReasoningEffortOffByModel(t *testing.T) {
	for _, tc := range []struct {
		name             string
		model            string
		effort           string
		wantThinking     any
		wantOutputConfig any
	}{
		// Non-Claude models must never receive thinking.disabled on Messages.
		{name: "gpt-6-astra off", model: "gpt-6-astra", effort: "off"},
		{name: "gpt-6-astra none", model: "gpt-6-astra", effort: "none"},
		{name: "gpt-6-astra disabled", model: "gpt-6-astra", effort: "disabled"},
		{name: "gpt-5.4 off", model: "gpt-5.4", effort: "off"},
		{name: "openai/gpt-6-astra off", model: "openai/gpt-6-astra", effort: "off"},
		{name: "deepseek-v4-pro off", model: "deepseek-v4-pro", effort: "off"},
		{name: "gemini-2.5-pro off", model: "gemini-2.5-pro", effort: "off"},
		{name: "unknown non-claude model off", model: "custom-model", effort: "off"},
		// Confirmed Claude models retain their exact existing behavior.
		{name: "claude-haiku-5-5 off", model: "claude-haiku-5-5", effort: "off", wantThinking: map[string]any{"type": "disabled"}},
		{name: "claude-sonnet-4-6 off", model: "claude-sonnet-4-6", effort: "off", wantThinking: map[string]any{"type": "disabled"}},
		{name: "claude-opus-4-6 off", model: "claude-opus-4-6", effort: "off", wantThinking: map[string]any{"type": "disabled"}},
		{name: "claude-3-7-sonnet dated off", model: "claude-3-7-sonnet-20250219", effort: "off", wantThinking: map[string]any{"type": "disabled"}},
		{name: "prefixed claude off", model: "anthropic/claude-sonnet-4-6", effort: "off", wantThinking: map[string]any{"type": "disabled"}},
		{name: "bedrock claude off", model: "us.anthropic.claude-haiku-4-5-20251001-v1:0", effort: "off", wantThinking: map[string]any{"type": "disabled"}},
		{name: "claude-sonnet-5-5 off", model: "claude-sonnet-5-5", effort: "off", wantThinking: map[string]any{"type": "between_tools"}, wantOutputConfig: map[string]any{"effort": "low"}},
		{name: "claude-opus-5-5 off", model: "claude-opus-5-5", effort: "off", wantOutputConfig: map[string]any{"effort": "low"}},
		{name: "claude-fable-5-1 off", model: "claude-fable-5-1", effort: "off", wantOutputConfig: map[string]any{"effort": "low"}},
		{name: "claude-mythos-preview off", model: "claude-mythos-preview", effort: "off", wantOutputConfig: map[string]any{"effort": "low"}},
		// Explicit non-off efforts still encode output_config.effort.
		{name: "gpt-6-astra explicit low", model: "gpt-6-astra", effort: "low", wantOutputConfig: map[string]any{"effort": "low"}},
		{name: "claude-haiku-5-5 explicit high", model: "claude-haiku-5-5", effort: "high", wantOutputConfig: map[string]any{"effort": "high"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{}
			if ok := ApplyReasoningEffort(body, "messages", tc.model, tc.effort); !ok {
				t.Fatalf("ApplyReasoningEffort(%q, %q) = false, want true", tc.model, tc.effort)
			}
			if !reflect.DeepEqual(body["thinking"], tc.wantThinking) {
				t.Fatalf("thinking = %#v, want %#v (body=%v)", body["thinking"], tc.wantThinking, body)
			}
			if !reflect.DeepEqual(body["output_config"], tc.wantOutputConfig) {
				t.Fatalf("output_config = %#v, want %#v (body=%v)", body["output_config"], tc.wantOutputConfig, body)
			}
		})
	}
}

func TestMessagesEffortRejectionRetryAndCache(t *testing.T) {
	const unsupportedNone = `{"type":"error","error":{"type":"invalid_request_error","message":"Unsupported value: 'none' is not supported with the 'gpt-6-astra' model. Supported values are: 'low', 'medium', 'high', 'xhigh', and 'max'."}}`

	t.Run("strips thinking on unsupported none 400, succeeds, and remembers for next call", func(t *testing.T) {
		var requests []map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			requests = append(requests, body)
			if body["thinking"] != nil {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = fmt.Fprint(w, unsupportedNone)
				return
			}
			_, _ = fmt.Fprint(w, `{"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`)
		}))
		defer srv.Close()

		client := New(Config{API: "messages", BaseURL: srv.URL, APIKey: "example-key", Model: "claude-haiku-5-5"})
		for i := range 2 {
			reply, err := client.Chat(context.Background(), Request{
				System:          "sys",
				Messages:        []Message{{Role: RoleUser, Content: "ping"}},
				MaxTokens:       64,
				DisableThinking: true,
			})
			if err != nil || reply.Text != "ok" {
				t.Fatalf("call %d: reply=%+v err=%v", i+1, reply, err)
			}
		}
		// Call 1: attempt 1 with thinking.disabled -> 400, attempt 2 without thinking -> 200.
		// Call 2: cached rejection -> 1 request without thinking -> 200.
		if len(requests) != 3 {
			t.Fatalf("requests = %d, want 3: %v", len(requests), requests)
		}
		if requests[0]["thinking"] == nil {
			t.Fatalf("first attempt should have sent thinking: %v", requests[0])
		}
		for _, idx := range []int{1, 2} {
			if _, ok := requests[idx]["thinking"]; ok {
				t.Fatalf("request %d unexpectedly sent thinking: %v", idx+1, requests[idx])
			}
			if _, ok := requests[idx]["output_config"]; ok {
				t.Fatalf("request %d unexpectedly sent output_config: %v", idx+1, requests[idx])
			}
		}

		// An off-only value rejection must not suppress an explicit non-off effort level.
		highClient := New(Config{API: "messages", BaseURL: srv.URL, APIKey: "example-key", Model: "claude-haiku-5-5", ReasoningEffort: "high"})
		if _, err := highClient.Chat(context.Background(), Request{
			Messages:  []Message{{Role: RoleUser, Content: "ping"}},
			MaxTokens: 64,
		}); err != nil {
			t.Fatalf("explicit high call failed: %v", err)
		}
		if len(requests) != 4 {
			t.Fatalf("requests after high call = %d, want 4", len(requests))
		}
		if oc, _ := requests[3]["output_config"].(map[string]any); oc["effort"] != "high" {
			t.Fatalf("explicit high effort was suppressed by off-only rejection: %v", requests[3])
		}
	})

	t.Run("strips output_config on unsupported field 400 and caches for all efforts", func(t *testing.T) {
		var requests []map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			requests = append(requests, body)
			if body["output_config"] != nil || body["thinking"] != nil {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = fmt.Fprint(w, `{"type":"error","error":{"type":"invalid_request_error","message":"Unsupported parameter: 'output_config'"}}`)
				return
			}
			_, _ = fmt.Fprint(w, `{"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`)
		}))
		defer srv.Close()

		client := New(Config{API: "messages", BaseURL: srv.URL, APIKey: "example-key", Model: "gpt-6-astra", ReasoningEffort: "low"})
		for i := range 2 {
			if reply, err := client.Chat(context.Background(), Request{Messages: []Message{{Role: RoleUser, Content: "ping"}}, MaxTokens: 64}); err != nil || reply.Text != "ok" {
				t.Fatalf("call %d: reply=%+v err=%v", i+1, reply, err)
			}
		}
		if len(requests) != 3 {
			t.Fatalf("requests = %d, want 3: %v", len(requests), requests)
		}
		if requests[0]["output_config"] == nil {
			t.Fatalf("first attempt should have sent output_config: %v", requests[0])
		}
		for _, idx := range []int{1, 2} {
			if _, ok := requests[idx]["output_config"]; ok {
				t.Fatalf("request %d unexpectedly sent output_config: %v", idx+1, requests[idx])
			}
		}
	})

	t.Run("unrelated 400 errors are never retried", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			body string
		}{
			{"prompt too long", `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 210000 tokens > 200000 maximum"}}`},
			{"context length code", `{"type":"error","error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"context length exceeded"}}`},
			{"max_tokens invalid", `{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: 100000 > 8192, which is the maximum allowed number of output tokens"}}`},
			{"tool_choice none", `{"type":"error","error":{"type":"invalid_request_error","message":"Unsupported value: 'invalid' for 'tool_choice'. Supported values are: 'auto', 'any', 'none'."}}`},
			{"policy ceiling", `{"type":"error","error":{"code":"reasoning_effort_above_ceiling","message":"reasoning_effort high exceeds the ceiling"}}`},
			{"echoed thinking in details", `{"error":{"message":"Unsupported parameter: temperature","param":"temperature","details":{"thinking":{"type":"disabled"}}}}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				calls := 0
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls++
					w.WriteHeader(http.StatusBadRequest)
					_, _ = fmt.Fprint(w, tc.body)
				}))
				defer srv.Close()

				client := New(Config{API: "messages", BaseURL: srv.URL, APIKey: "example-key", Model: "claude-haiku-5-5"})
				_, err := client.Chat(context.Background(), Request{
					Messages:        []Message{{Role: RoleUser, Content: "ping"}},
					MaxTokens:       64,
					DisableThinking: true,
				})
				if err == nil {
					t.Fatal("expected 400 error, got nil")
				}
				if calls != 1 {
					t.Fatalf("calls = %d, want 1 (must not retry unrelated 400)", calls)
				}
			})
		}
	})
}

func TestMessagesRejectsEffortClassification(t *testing.T) {
	for _, tc := range []struct {
		name           string
		body           string
		wantRejected   bool
		wantAllEfforts bool
	}{
		{"real gpt-6-astra unsupported none", `{"type":"error","error":{"type":"invalid_request_error","message":"Unsupported value: 'none' is not supported with the 'gpt-6-astra' model. Supported values are: 'low', 'medium', 'high', 'xhigh', and 'max'."}}`, true, false},
		{"thinking parameter unsupported", `{"type":"error","error":{"type":"invalid_request_error","message":"Unsupported parameter: 'thinking'"}}`, true, true},
		{"output_config unknown field", `{"type":"error","error":{"type":"invalid_request_error","message":"Unknown field: output_config"}}`, true, true},
		{"thinking is not supported", `{"type":"error","error":{"type":"invalid_request_error","message":"thinking is not supported for this model"}}`, true, true},
		{"model does not support output_config", `{"type":"error","error":{"type":"invalid_request_error","message":"this model does not support output_config"}}`, true, true},
		{"thinking.type disabled rejected", `{"type":"error","error":{"type":"invalid_request_error","message":"thinking.type: 'disabled' is not supported for this model"}}`, true, false},
		{"thinking cannot be disabled", `{"type":"error","error":{"type":"invalid_request_error","message":"thinking cannot be disabled for this model"}}`, true, false},
		{"output_config.effort invalid value", `{"type":"error","error":{"type":"invalid_request_error","message":"output_config.effort: invalid value 'max'"}}`, true, false},
		{"pydantic thinking extra field", `{"detail":[{"loc":["body","thinking"],"msg":"Extra inputs are not permitted"}]}`, true, true},
		{"pydantic output_config enum", `{"detail":[{"loc":["body","output_config","effort"],"msg":"Input should be 'low', 'medium' or 'high'"}]}`, true, false},
		{"openai unsupported_value with param", `{"error":{"code":"unsupported_value","message":"Unsupported value: 'none'","param":"reasoning_effort"}}`, true, false},
		{"prompt too long not retried", `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 210000 tokens > 200000 maximum"}}`, false, false},
		{"max_tokens not retried", `{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: 100000 > 8192"}}`, false, false},
		{"tool_choice none not retried", `{"type":"error","error":{"type":"invalid_request_error","message":"Unsupported value: 'invalid' for 'tool_choice'. Supported values are: 'auto', 'any', 'none'."}}`, false, false},
		{"context_length_exceeded code not retried", `{"error":{"code":"context_length_exceeded","message":"thinking exceeded context"}}`, false, false},
		{"model_not_found code not retried", `{"error":{"code":"model_not_found","message":"thinking not supported"}}`, false, false},
		{"policy ceiling code not retried", `{"error":{"code":"reasoning_effort_above_ceiling","message":"reasoning_effort high exceeds the ceiling"}}`, false, false},
		{"other param not retried", `{"error":{"message":"Unsupported parameter","param":"temperature"}}`, false, false},
		{"echoed thinking in details not retried", `{"error":{"message":"Unsupported parameter: max_tokens","param":"max_tokens","details":{"thinking":{"type":"disabled"}}}}`, false, false},
		{"model unsupported not retried", `{"type":"error","error":{"type":"invalid_request_error","message":"model 'gpt-6-astra' is not supported"}}`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotRejected, gotAll := MessagesRejectsEffort([]byte(tc.body))
			if gotRejected != tc.wantRejected || gotAll != tc.wantAllEfforts {
				t.Fatalf("MessagesRejectsEffort() = (%v, %v), want (%v, %v)", gotRejected, gotAll, tc.wantRejected, tc.wantAllEfforts)
			}
		})
	}
}

func TestMessagesEffortCacheScopeAndExpiry(t *testing.T) {
	oldNow := now
	current := time.Now()
	now = func() time.Time { return current }
	t.Cleanup(func() { now = oldNow })

	base := messagesEffortCacheKey("https://gw.example.com", "k1", "gpt-6-astra", "node-a")
	if base != messagesEffortCacheKey("https://gw.example.com/", "k1", "gpt-6-astra", "node-a") {
		t.Fatal("trailing slash split one connection's cache key")
	}
	if messagesEffortCacheKey("https://gw.example.com/v1", "k1", "gpt-6-astra", "node-a") !=
		messagesEffortCacheKey("https://gw.example.com/v1/messages", "k1", "gpt-6-astra", "node-a") {
		t.Fatal("pasted /v1/messages suffix split one connection's cache key")
	}
	for _, other := range []string{
		messagesEffortCacheKey("https://other.example.com", "k1", "gpt-6-astra", "node-a"),
		messagesEffortCacheKey("https://gw.example.com", "k2", "gpt-6-astra", "node-a"),
		messagesEffortCacheKey("https://gw.example.com", "k1", "claude-haiku-5-5", "node-a"),
		messagesEffortCacheKey("https://gw.example.com", "k1", "gpt-6-astra", "node-b"),
	} {
		if other == base {
			t.Fatal("different baseURL, key, model, or route shared a cache key")
		}
	}

	cache := &messagesEffortCache{}
	for i := 0; i < messagesEffortCompatLimit+10; i++ {
		current = current.Add(time.Second)
		cache.rememberMessagesEffortRejection(fmt.Sprintf("entry-%d", i), "off", true)
	}
	if len(cache.entries) != messagesEffortCompatLimit {
		t.Fatalf("cache size = %d, want %d", len(cache.entries), messagesEffortCompatLimit)
	}
	if cache.omitMessagesEffort("entry-0", "off") {
		t.Fatal("oldest entry was not evicted")
	}
	if !cache.omitMessagesEffort(fmt.Sprintf("entry-%d", messagesEffortCompatLimit+9), "high") {
		t.Fatal("newest all-efforts entry did not match high")
	}

	cache.rememberMessagesEffortRejection("off-only", "none", false)
	if !cache.omitMessagesEffort("off-only", "off") || !cache.omitMessagesEffort("off-only", "disabled") {
		t.Fatal("off-only rejection did not match off/disabled spellings")
	}
	if cache.omitMessagesEffort("off-only", "high") {
		t.Fatal("off-only rejection suppressed explicit high effort")
	}
	current = current.Add(2 * time.Hour)
	if cache.omitMessagesEffort("off-only", "off") {
		t.Fatal("expired off-only entry still applied")
	}
}

func TestMessagesEffortForRequestWithModelCapabilities(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  Config
		req  Request
		want string
	}{
		{
			name: "gpt-6-astra with catalog efforts maps DisableThinking to lowest effort",
			cfg:  Config{Model: "gpt-6-astra", ReasoningEffort: "high", ModelEfforts: []string{"low", "medium", "high", "xhigh", "max"}},
			req:  Request{DisableThinking: true},
			want: "low",
		},
		{
			name: "gpt-6-astra without catalog efforts omits DisableThinking",
			cfg:  Config{Model: "gpt-6-astra", ReasoningEffort: "high"},
			req:  Request{DisableThinking: true},
			want: "",
		},
		{
			name: "ModelNoEffort suppresses DisableThinking and explicit effort",
			cfg:  Config{Model: "claude-haiku-5-5", ReasoningEffort: "high", ModelNoEffort: true},
			req:  Request{DisableThinking: true},
			want: "",
		},
		{
			name: "claude-haiku-5-5 with catalog efforts keeps off for DisableThinking",
			cfg:  Config{Model: "claude-haiku-5-5", ModelEfforts: []string{"low", "medium", "high"}},
			req:  Request{DisableThinking: true},
			want: "off",
		},
		{
			name: "non-claude with medium+high catalog picks medium as lowest",
			cfg:  Config{Model: "gpt-6-astra", ModelEfforts: []string{"medium", "high"}},
			req:  Request{DisableThinking: true},
			want: "medium",
		},
		{
			name: "unsupported configured effort dropped when catalog excludes it",
			cfg:  Config{Model: "gpt-6-astra", ReasoningEffort: "max", ModelEfforts: []string{"low", "medium"}},
			req:  Request{},
			want: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := messagesEffortForRequest(tc.cfg, tc.req); got != tc.want {
				t.Fatalf("messagesEffortForRequest() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestMessagesGatewayErrorSummaryExcludesPlainBodyAndRedactsSecrets(t *testing.T) {
	answer := func(status int, body string, secrets ...string) error {
		return newHTTPError(&http.Response{StatusCode: status, Header: http.Header{}}, []byte(body), secrets...)
	}

	// Plain non-JSON body never yields a GatewayErrorMessage (#18514).
	if got := GatewayErrorMessage(answer(502, "private-provider-token private-instruction")); got != "" {
		t.Fatalf("plain body GatewayErrorMessage = %q, want empty", got)
	}
	if strings.Contains(LogReason(answer(502, "private-provider-token")), "private-") {
		t.Fatal("LogReason leaked plain body")
	}

	// Structured JSON error.message is extracted, redacted, single-lined, and clipped to 120 runes.
	msg := "Unsupported value:\n\t'none' for Bearer tok-secret-123 and sk-ant-abcdef123456 and api_key=mykey99 and https://u:pass@gw.example.com with extra trailing context that pushes the message past one hundred twenty characters"
	body, _ := json.Marshal(map[string]any{
		"type": "error",
		"error": map[string]any{
			"type":    "invalid_request_error",
			"message": msg,
		},
	})
	got := GatewayErrorMessage(answer(400, string(body), "tok-secret-123"))
	if got == "" {
		t.Fatal("expected sanitized summary for structured JSON error.message")
	}
	if len([]rune(got)) > gatewayErrorMessageMaxRunes {
		t.Fatalf("summary rune len = %d, want <= %d: %q", len([]rune(got)), gatewayErrorMessageMaxRunes, got)
	}
	for _, secret := range []string{"tok-secret-123", "sk-ant-abcdef123456", "mykey99", "u:pass"} {
		if strings.Contains(got, secret) {
			t.Fatalf("GatewayErrorMessage leaked %q in %q", secret, got)
		}
	}
	if strings.ContainsAny(got, "\n\r\t") {
		t.Fatalf("GatewayErrorMessage kept control whitespace: %q", got)
	}
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("long summary was not clipped with ellipsis: %q", got)
	}
	// Multi-byte UTF-8 clipping must count runes, not bytes.
	cjkBody, _ := json.Marshal(map[string]any{"error": map[string]any{"message": strings.Repeat("错", 150)}})
	cjkGot := GatewayErrorMessage(answer(400, string(cjkBody)))
	if len([]rune(cjkGot)) != gatewayErrorMessageMaxRunes {
		t.Fatalf("CJK summary rune len = %d, want %d", len([]rune(cjkGot)), gatewayErrorMessageMaxRunes)
	}
	// LogReason remains unchanged (never appends error.message).
	if lr := LogReason(answer(400, string(body))); lr != "ai: HTTP 400 invalid_request_error" {
		t.Fatalf("LogReason changed: %q", lr)
	}
}
