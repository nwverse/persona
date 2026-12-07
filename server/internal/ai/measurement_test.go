package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestModelMeasurementsFollowWireAndJSONRecovery(t *testing.T) {
	var records []string
	oldLog := logf
	logf = func(format string, args ...any) { records = append(records, fmt.Sprintf(format, args...)) }
	t.Cleanup(func() { logf = oldLog })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		if body["output_config"] != nil {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"message":"unknown field output_config"}}`)
			return
		}
		stop, reply := "end_turn", `{"answer":"it\'s fine"}`
		if body["max_tokens"] == float64(400) {
			stop, reply = "max_tokens", `{"answer":"private-reply`
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"stop_reason": stop, "content": []any{map[string]any{"type": "text", "text": reply}},
		})
	}))
	defer srv.Close()

	client := New(Config{BaseURL: srv.URL, APIKey: "private-key", Model: "claude-opus-5-5"}).
		WithMeasurementPurpose("assistant.route")
	var out struct{ Answer string }
	err := client.JSONRequest(context.Background(), Request{
		System: "private-prompt", MaxTokens: 400, DisableThinking: true,
	}, &out)
	if err != nil || out.Answer != "it's fine" {
		t.Fatalf("answer = %q, err = %v", out.Answer, err)
	}
	logs := strings.Join(records, "\n")
	for _, want := range []string{
		`purpose="assistant.route" model="claude-opus-5-5"`,
		`effort="low"`,
		`effort=""`,
		"max_tokens=400 ok=true truncated=true",
		"max_tokens=800 ok=true truncated=false",
		"attempts=2 escape_retry=true truncated_error=false deadline=false ok=true",
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("missing measurement %q in %s", want, logs)
		}
	}
	for _, private := range []string{"private-key", "private-prompt", "private-reply"} {
		if strings.Contains(logs, private) {
			t.Error("measurement contained private input")
		}
	}
}

type measurementTimeoutBody struct{}

func (measurementTimeoutBody) Read([]byte) (int, error) { return 0, context.DeadlineExceeded }
func (measurementTimeoutBody) Close() error             { return nil }

func TestModelBodyTimeoutRecordedOnce(t *testing.T) {
	var records []string
	oldLog := logf
	logf = func(format string, args ...any) { records = append(records, fmt.Sprintf(format, args...)) }
	t.Cleanup(func() { logf = oldLog })

	body := measuredBody{
		ReadCloser: measurementTimeoutBody{},
		client:     New(Config{Model: "test-model", API: "messages"}).WithMeasurementPurpose("assistant.route"),
		streaming:  true,
	}
	for range 2 {
		n, err := body.Read(make([]byte, 1))
		if n != 0 || err != context.DeadlineExceeded {
			t.Fatalf("Read = %d, %v", n, err)
		}
	}
	if len(records) != 1 || !strings.Contains(records[0], "streaming=true") {
		t.Fatalf("measurements = %v", records)
	}
}
