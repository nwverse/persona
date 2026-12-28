package ai

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

const responsesNoneRejected = `{"error":{"message":"Unsupported value: 'none' is not supported with the 'chat-latest' model. Supported values are: 'medium'.","param":"reasoning.effort","code":"unsupported_value"}}`

func TestResponsesReasoningEffortCompatibility(t *testing.T) {
	const responsesNoneNoLevels = `{"error":{"message":"Unsupported value: 'none' is not supported.","param":"reasoning.effort","code":"unsupported_value"}}`
	const responsesForbiddenOff = `{"error":{"code":"reasoning_effort_not_allowed","message":"Reasoning effort 'none' is not allowed."}}`
	const responsesGeneric403 = `{"error":{"type":"permission_error","message":"Unsupported value: 'none' is not supported."}}`

	for _, tc := range []struct {
		name, base, model, effort, rejection string
		status                               int
		efforts                              []string
		disable, rejectAll, repeatRejection  bool
		want                                 []string
		wantError                            bool
	}{
		{name: "official stored Off", base: "https://api.openai.com/v1", model: "chat-latest", effort: "off", want: []string{""}},
		{name: "official request Off", base: "https://api.openai.com/v1", model: "chat-latest", effort: "medium", disable: true, want: []string{""}},
		{name: "official explicit Medium", base: "https://api.openai.com/v1", model: "chat-latest", effort: "medium", want: []string{"medium"}},
		{name: "compatible alias keeps Off", base: "https://gateway.example/v1", model: "chat-latest", effort: "off", want: []string{"none"}},
		{name: "other official model keeps Off", base: "https://api.openai.com/v1", model: "other-model", effort: "off", want: []string{"none"}},
		{name: "unlisted model rejects Off with listed level", base: "https://gateway.example/v1", model: "fixture-model", effort: "off", rejection: responsesNoneRejected, want: []string{"none", "medium"}},
		{name: "unlisted model rejects Off without listed levels", base: "https://gateway.example/v1", model: "fixture-model", effort: "off", rejection: responsesNoneNoLevels, want: []string{"none", ""}},
		{name: "declared ModelEfforts uses lowest declared level", base: "https://gateway.example/v1", model: "fixture-model", effort: "off", efforts: []string{"low", "high"}, rejection: responsesNoneRejected, want: []string{"none", "low"}},
		{name: "http 422 rejects Off with listed level", base: "https://gateway.example/v1", model: "fixture-model", effort: "off", status: http.StatusUnprocessableEntity, rejection: responsesNoneRejected, want: []string{"none", "medium"}},
		{name: "http 403 reasoning_effort_not_allowed falls back to low", base: "https://gateway.example/v1", model: "fixture-model", effort: "off", status: http.StatusForbidden, rejection: responsesForbiddenOff, want: []string{"none", "low"}},
		{name: "generic http 403 does not retry", base: "https://gateway.example/v1", model: "fixture-model", effort: "off", status: http.StatusForbidden, rejection: responsesGeneric403, want: []string{"none"}, wantError: true},
		{name: "fallback level also rejected strips reasoning once", base: "https://gateway.example/v1", model: "fixture-model", effort: "off", rejection: responsesNoneRejected, rejectAll: true, want: []string{"none", "medium", ""}},
		{name: "repeated rejection stays bounded and final", base: "https://gateway.example/v1", model: "fixture-model", effort: "off", rejection: responsesNoneRejected, rejectAll: true, repeatRejection: true, want: []string{"none", "medium", ""}, wantError: true},
		{name: "explicit non-Off rejection", base: "https://gateway.example/v1", model: "fixture-model", effort: "high", rejection: strings.Replace(responsesNoneRejected, "'none'", "'high'", 1), want: []string{"high"}, wantError: true},
		{name: "other parameter error", base: "https://gateway.example/v1", model: "fixture-model", effort: "off", rejection: strings.Replace(responsesNoneRejected, "reasoning.effort", "text.format", 1), want: []string{"none"}, wantError: true},
		{name: "policy error", base: "https://gateway.example/v1", model: "fixture-model", effort: "off", rejection: strings.Replace(responsesNoneRejected, "unsupported_value", "reasoning_effort_above_ceiling", 1), want: []string{"none"}, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			apiKey := "fixture-key-" + tc.name
			cacheKey := responsesEffortCacheKey(tc.base, apiKey, tc.model, "")
			t.Cleanup(func() {
				processResponsesEffortCache.mu.Lock()
				delete(processResponsesEffortCache.entries, cacheKey)
				processResponsesEffortCache.mu.Unlock()
			})
			calls := 0
			status := tc.status
			if status == 0 {
				status = http.StatusBadRequest
			}
			client := NewWith(Config{API: "responses", BaseURL: tc.base, APIKey: apiKey, Model: tc.model, ReasoningEffort: tc.effort, ModelEfforts: tc.efforts}, roundTripFunc(func(req *http.Request) (*http.Response, error) {
				defer req.Body.Close()
				var body struct {
					Reasoning *struct{ Effort string } `json:"reasoning"`
				}
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				effort := ""
				if body.Reasoning != nil {
					effort = body.Reasoning.Effort
				}
				calls++
				if calls > len(tc.want) || effort != tc.want[calls-1] || (effort == "" && body.Reasoning != nil) {
					t.Errorf("call %d reasoning = %#v, want sequence %v", calls, body.Reasoning, tc.want)
				}
				rejection := tc.rejection
				if tc.model == "chat-latest" && strings.HasPrefix(tc.base, "https://api.openai.com/") && effort != "medium" {
					rejection = responsesNoneRejected
				}
				shouldReject := tc.repeatRejection || (tc.rejectAll && body.Reasoning != nil) ||
					(effort == "none") || (tc.effort != "" && !ChatNoThinking(tc.effort) && effort == tc.effort)
				if rejection != "" && shouldReject {
					return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(rejection)), Request: req}, nil
				}
				return okStreamResponse(req, "responses"), nil
			}))
			reply, err := client.Chat(t.Context(), shortRequest(tc.disable))
			if (err != nil) != tc.wantError || !tc.wantError && reply.Text != "ok" || calls != len(tc.want) {
				t.Errorf("reply = %+v, err = %v, calls = %d, want %d calls (error %v)", reply, err, calls, len(tc.want), tc.wantError)
			}
		})
	}
}

func TestResponsesStreamOffRejectionRetriesOnce(t *testing.T) {
	const sseRejectNone = "event: response.failed\n" +
		`data: {"type":"response.failed","response":{"error":{"code":"invalid_request_error","message":"Unsupported value: 'none' is not supported with the 'fixture-model' model. Supported values are: 'low', 'medium', 'high', 'xhigh', and 'max'."}}}` + "\n\n"
	const sseRejectLow = "event: response.failed\n" +
		`data: {"type":"response.failed","response":{"error":{"code":"invalid_request_error","message":"Unsupported value: 'low' is not supported with the 'fixture-model' model. Supported values are: 'medium', 'high'."}}}` + "\n\n"
	const sseRejectForbidden = "event: response.failed\n" +
		`data: {"type":"response.failed","response":{"error":{"code":"reasoning_effort_not_allowed","message":"Reasoning effort 'none' is not allowed."}}}` + "\n\n"
	const sseRejectAfterText = "event: response.output_text.delta\n" +
		`data: {"type":"response.output_text.delta","delta":"partial"}` + "\n\n" + sseRejectNone
	const sseRejectCeiling = "event: response.failed\n" +
		`data: {"type":"response.failed","response":{"error":{"code":"reasoning_effort_above_ceiling","param":"reasoning.effort","message":"Unsupported value: 'none' is not supported."}}}` + "\n\n"
	const sseRejectMediumOnly = "event: response.failed\n" +
		`data: {"type":"response.failed","response":{"error":{"code":"unsupported_value","param":"reasoning.effort","message":"Unsupported value: 'none' is not supported with the 'fixture-model' model. Supported values are: 'medium'."}}}` + "\n\n"
	const sseRejectRateLimit = "event: response.failed\n" +
		`data: {"type":"response.failed","response":{"error":{"code":"rate_limit_exceeded","message":"Unsupported value: 'none' is not supported with 'low'."}}}` + "\n\n"
	const http400OmittedParam = `{"error":{"code":"invalid_request_error","message":"Unsupported value: 'none' is not supported with the 'fixture-model' model. Supported values are: 'low', 'medium', 'high'."}}`

	for _, tc := range []struct {
		name            string
		status          int
		body            string
		fallbackBody    string
		repeatRejection bool
		wantEfforts     []string
		wantError       bool
	}{
		{name: "sse response.failed falls back to lowest listed tier", status: http.StatusOK, body: sseRejectNone, wantEfforts: []string{"none", "low"}},
		{name: "sse param reasoning.effort medium-only falls back to medium", status: http.StatusOK, body: sseRejectMediumOnly, wantEfforts: []string{"none", "medium"}},
		{name: "sse reasoning_effort_not_allowed falls back to low", status: http.StatusOK, body: sseRejectForbidden, wantEfforts: []string{"none", "low"}},
		{name: "http 400 without param falls back to lowest listed tier", status: http.StatusBadRequest, body: http400OmittedParam, wantEfforts: []string{"none", "low"}},
		{name: "sse fallback rejection strips reasoning once", status: http.StatusOK, body: sseRejectNone, fallbackBody: sseRejectLow, wantEfforts: []string{"none", "low", ""}},
		{name: "repeated sse rejection stays bounded and final", status: http.StatusOK, body: sseRejectNone, fallbackBody: sseRejectLow, repeatRejection: true, wantEfforts: []string{"none", "low", ""}, wantError: true},
		{name: "sse failure after output delta never retries", status: http.StatusOK, body: sseRejectAfterText, wantEfforts: []string{"none"}, wantError: true},
		{name: "sse ceiling code never retries", status: http.StatusOK, body: sseRejectCeiling, wantEfforts: []string{"none"}, wantError: true},
		{name: "sse recognized limit code never retries", status: http.StatusOK, body: sseRejectRateLimit, wantEfforts: []string{"none"}, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			baseURL := "https://responses-stream-off.example/v1"
			apiKey := "fixture-key-" + tc.name
			cacheKey := responsesEffortCacheKey(baseURL, apiKey, "fixture-model", "")
			t.Cleanup(func() {
				gates.Delete(modelGateID("responses", baseURL, apiKey, "fixture-model"))
				gates.Delete(credentialGateID("responses", baseURL, apiKey))
				processResponsesEffortCache.mu.Lock()
				delete(processResponsesEffortCache.entries, cacheKey)
				processResponsesEffortCache.mu.Unlock()
			})
			client := NewWith(Config{API: "responses", BaseURL: baseURL, APIKey: apiKey, Model: "fixture-model", ReasoningEffort: "medium"}, roundTripFunc(func(req *http.Request) (*http.Response, error) {
				defer req.Body.Close()
				var body struct {
					Reasoning *struct{ Effort string } `json:"reasoning"`
				}
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				effort := ""
				if body.Reasoning != nil {
					effort = body.Reasoning.Effort
				}
				calls++
				if calls > len(tc.wantEfforts) || effort != tc.wantEfforts[calls-1] {
					t.Errorf("call %d effort = %q, want sequence %v", calls, effort, tc.wantEfforts)
				}
				respBody := ""
				switch {
				case effort == "none":
					respBody = tc.body
				case tc.fallbackBody != "" && effort != "":
					respBody = tc.fallbackBody
				case tc.repeatRejection:
					respBody = tc.body
				}
				if respBody != "" {
					h := make(http.Header)
					if tc.status == http.StatusOK {
						h.Set("Content-Type", "text/event-stream")
					}
					return &http.Response{StatusCode: tc.status, Header: h, Body: io.NopCloser(strings.NewReader(respBody)), Request: req}, nil
				}
				return okStreamResponse(req, "responses"), nil
			}))
			reply, err := client.Chat(t.Context(), shortRequest(true))
			if (err != nil) != tc.wantError || (!tc.wantError && reply.Text != "ok") || calls != len(tc.wantEfforts) {
				t.Errorf("reply = %+v, err = %v, calls = %d, want %d calls (wantError=%v)", reply, err, calls, len(tc.wantEfforts), tc.wantError)
			}
		})
	}
}

func TestResponsesEffortRejectionCache(t *testing.T) {
	oldNow := now
	current := time.Now()
	now = func() time.Time { return current }
	t.Cleanup(func() { now = oldNow })

	var efforts []string
	baseURL := "https://responses-cache.example/v1"
	apiKey := "cache-fixture-key"
	cacheKey := responsesEffortCacheKey(baseURL, apiKey, "fixture-model", "")
	t.Cleanup(func() {
		processResponsesEffortCache.mu.Lock()
		delete(processResponsesEffortCache.entries, cacheKey)
		processResponsesEffortCache.mu.Unlock()
	})
	client := NewWith(Config{API: "responses", BaseURL: baseURL, APIKey: apiKey, Model: "fixture-model", ReasoningEffort: "off"}, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		defer req.Body.Close()
		var body struct {
			Reasoning *struct{ Effort string } `json:"reasoning"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		effort := ""
		if body.Reasoning != nil {
			effort = body.Reasoning.Effort
		}
		efforts = append(efforts, effort)
		if effort == "none" {
			return &http.Response{StatusCode: http.StatusBadRequest, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(responsesNoneRejected)), Request: req}, nil
		}
		return okStreamResponse(req, "responses"), nil
	}))

	// Call 1: none -> 400 listing medium -> retries at medium.
	if _, err := client.Chat(t.Context(), shortRequest(true)); err != nil {
		t.Fatal(err)
	}
	// Call 2: hits cache, goes straight to medium in 1 request.
	if _, err := client.Chat(t.Context(), shortRequest(true)); err != nil {
		t.Fatal(err)
	}
	// Explicit non-off call is not suppressed by off-only rejection.
	highClient := NewWith(Config{API: "responses", BaseURL: baseURL, APIKey: apiKey, Model: "fixture-model", ReasoningEffort: "high"}, client.http.Transport)
	if _, err := highClient.Chat(t.Context(), shortRequest(false)); err != nil {
		t.Fatal(err)
	}
	// After 2h TTL expiry, probes none again and learns medium again.
	current = current.Add(2 * time.Hour)
	if _, err := client.Chat(t.Context(), shortRequest(true)); err != nil {
		t.Fatal(err)
	}
	want := []string{"none", "medium", "medium", "high", "none", "medium"}
	if len(efforts) != len(want) {
		t.Fatalf("efforts = %v, want %v", efforts, want)
	}
	for i := range want {
		if efforts[i] != want[i] {
			t.Fatalf("efforts[%d] = %q, want %q (all=%v)", i, efforts[i], want[i], efforts)
		}
	}
}
