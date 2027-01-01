package ai

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestRequestEffectiveEffort(t *testing.T) {
	for _, tc := range []struct {
		api, model, level, want string
	}{
		{"messages", "generic", "off", "off"},
		{"messages", "claude-sonnet-5-5", "off", "low"},
		{"messages", "claude-opus-5-5", "off", "low"},
		{"messages", "generic", "minimal", ""},
		{"messages", "generic", "xhigh", "xhigh"},
		{"chat", "generic", "disabled", "off"},
		{"chat", "generic", "minimal", "minimal"},
		{"responses", "generic", "none", "off"},
		{"responses", "generic", "max", "max"},
		{"responses", "chat-latest", "high", ""},
	} {
		t.Run(tc.api+"/"+tc.model+"/"+tc.level, func(t *testing.T) {
			cfg := Config{API: tc.api, Model: tc.model, ReasoningEffort: tc.level, BaseURL: "https://api.openai.com/v1", APIKey: "fixture"}
			client := NewWith(cfg, roundTripFunc(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				if tc.want == "" && (body["reasoning"] != nil || body["thinking"] != nil || body["output_config"] != nil) {
					t.Errorf("unexpected effort in %v", body)
				}
				return okStreamResponse(r, tc.api), nil
			}))
			req := shortRequest(false)
			var got []string
			req.OnEffort = func(level string) { got = append(got, level) }
			if _, err := client.Chat(t.Context(), req); err != nil || !slices.Equal(got, []string{tc.want}) {
				t.Fatalf("reported %q, want %q: %v", got, tc.want, err)
			}
		})
	}
}

func TestRequestEffectiveEffortClearedOnCompatibilityRetry(t *testing.T) {
	for _, tc := range []struct{ api, field, rejection string }{
		{"messages", "thinking", `{"error":{"message":"Unsupported parameter: 'thinking'"}}`},
		{"chat", "reasoning_effort", `{"error":{"message":"Unsupported parameter: 'reasoning_effort'"}}`},
		{"responses", "reasoning", `{"error":{"message":"Unsupported value: 'none' is not supported.","param":"reasoning.effort","code":"unsupported_value"}}`},
	} {
		t.Run(tc.api, func(t *testing.T) {
			cfg := Config{API: tc.api, Model: "retry-" + tc.api, BaseURL: "https://retry.example/v1", APIKey: "fixture", ReasoningEffort: "high"}
			t.Cleanup(func() {
				clearEffortCachesForTest(cfg)
			})
			calls := 0
			client := NewWith(cfg, roundTripFunc(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				calls++
				if (body[tc.field] != nil) != (calls == 1) {
					t.Errorf("attempt %d: %v", calls, body)
				}
				if calls == 1 {
					return &http.Response{StatusCode: http.StatusBadRequest, Header: make(http.Header), Request: r, Body: io.NopCloser(strings.NewReader(tc.rejection))}, nil
				}
				return okStreamResponse(r, tc.api), nil
			}))
			var got []string
			req := shortRequest(true)
			req.OnEffort = func(level string) { got = append(got, level) }
			if _, err := client.Chat(t.Context(), req); err != nil || !slices.Equal(got, []string{"off", ""}) {
				t.Fatalf("retry reported %q: %v", got, err)
			}
			got = nil
			if _, err := client.Chat(t.Context(), req); err != nil || !slices.Equal(got, []string{""}) {
				t.Fatalf("cached rejection reported %q: %v", got, err)
			}
		})
	}
}

func TestRequestEffectiveEffortUpdatedOnLowestFallback(t *testing.T) {
	for _, tc := range []struct{ api, rejection, wantFallback string }{
		{"messages", `{"type":"error","error":{"type":"invalid_request_error","message":"Unsupported value: 'none' is not supported. Supported values are: 'low', 'medium', 'high'."}}`, "low"},
		{"chat", `{"detail":[{"loc":["body","reasoning_effort"],"msg":"Input should be 'minimal', 'low', 'medium' or 'high'","type":"enum"}]}`, "minimal"},
		{"responses", responsesNoneRejected, "medium"},
	} {
		t.Run(tc.api, func(t *testing.T) {
			cfg := Config{API: tc.api, Model: "fallback-" + tc.api, BaseURL: "https://fallback.example/v1", APIKey: "fixture", ReasoningEffort: "high"}
			t.Cleanup(func() {
				clearEffortCachesForTest(cfg)
			})
			calls := 0
			client := NewWith(cfg, roundTripFunc(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				calls++
				if calls == 1 {
					return &http.Response{StatusCode: http.StatusBadRequest, Header: make(http.Header), Request: r, Body: io.NopCloser(strings.NewReader(tc.rejection))}, nil
				}
				return okStreamResponse(r, tc.api), nil
			}))
			var got []string
			req := shortRequest(true)
			req.OnEffort = func(level string) { got = append(got, level) }
			if _, err := client.Chat(t.Context(), req); err != nil || !slices.Equal(got, []string{"off", tc.wantFallback}) {
				t.Fatalf("retry reported %q, want [off %s]: %v", got, tc.wantFallback, err)
			}
			got = nil
			if _, err := client.Chat(t.Context(), req); err != nil || !slices.Equal(got, []string{tc.wantFallback}) {
				t.Fatalf("cached fallback reported %q, want [%s]: %v", got, tc.wantFallback, err)
			}
		})
	}
}

func clearEffortCachesForTest(cfg Config) {
	msgKey := messagesEffortCacheKey(cfg.BaseURL, cfg.APIKey, cfg.Model, cfg.ViaMachine)
	processMessagesEffortCache.mu.Lock()
	delete(processMessagesEffortCache.entries, msgKey)
	processMessagesEffortCache.mu.Unlock()
	chatKey := chatEffortCacheKey(cfg.BaseURL, cfg.APIKey, cfg.Model, cfg.ViaMachine)
	processChatEffortCache.mu.Lock()
	delete(processChatEffortCache.entries, chatKey)
	processChatEffortCache.mu.Unlock()
	respKey := responsesEffortCacheKey(cfg.BaseURL, cfg.APIKey, cfg.Model, cfg.ViaMachine)
	processResponsesEffortCache.mu.Lock()
	delete(processResponsesEffortCache.entries, respKey)
	processResponsesEffortCache.mu.Unlock()
}
