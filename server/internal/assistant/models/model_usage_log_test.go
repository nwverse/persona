package models

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
)

// model_usage log lines must start with "model_usage level=<LEVEL> ..." so that when formatted by a standard
// logger ("assistant: 2006/01/02 15:04:05 ..."), no extra token sits between the timestamp and " model_usage ".
// External usage scanners take the last two whitespace-separated fields before " model_usage "
// and parse them with "2006/01/02 15:04:05".
func TestModelUsageLogFormatTimestampAdjacent(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := context.Background()

	usage := ai.Usage{InputTokens: 12, OutputTokens: 8, CacheReadInputTokens: 4, CacheCreationInputTokens: 2}
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":   "test-model",
			"usage":   usage,
			"content": []map[string]string{{"type": "text", "text": "ok"}},
		})
	}))
	defer okSrv.Close()

	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"boom"}}`))
	}))
	defer errSrv.Close()

	if _, err := s.CountedClient("inbox.triage", "inbox_group", "openai", ai.Config{
		BaseURL: okSrv.URL, APIKey: "k", Model: "test-model",
	}).Complete(ctx, "", "hello", 16); err != nil {
		t.Fatalf("ok call failed: %v", err)
	}

	if _, err := s.CountedClient("translate", "", "openai", ai.Config{
		BaseURL: errSrv.URL, APIKey: "k", Model: "test-model",
	}).Complete(ctx, "", "hello", 16); err == nil {
		t.Fatal("expected error call to fail")
	}

	var usageLines []string
	for _, entry := range f.Logs() {
		if strings.Contains(entry, "model_usage ") {
			usageLines = append(usageLines, entry)
		}
	}
	if len(usageLines) != 2 {
		t.Fatalf("expected 2 model_usage log lines, got %d: %q", len(usageLines), usageLines)
	}

	wantPrefixes := []string{
		"model_usage level=INFO purpose=inbox.triage operation=inbox_group route=api provider=openai model=test-model result=ok usage_reported=true input_tokens=12 output_tokens=8 cache_read_input_tokens=4 cache_creation_input_tokens=2",
		"model_usage level=ERROR purpose=translate operation= route=api provider=openai model=test-model result=error usage_reported=false input_tokens=0 output_tokens=0 cache_read_input_tokens=0 cache_creation_input_tokens=0 error=",
	}
	for i, raw := range usageLines {
		if !strings.HasPrefix(raw, wantPrefixes[i]) {
			t.Errorf("line %d = %q, want prefix %q", i, raw, wantPrefixes[i])
		}
		// Simulate the real assistant logger ("assistant: YYYY/MM/DD HH:MM:SS <msg>") and verify that
		// the two fields immediately preceding " model_usage " parse as "2006/01/02 15:04:05".
		var buf bytes.Buffer
		log.New(&buf, "assistant: ", log.LstdFlags).Print(raw)
		formatted := strings.TrimSpace(buf.String())
		prefix, _, ok := strings.Cut(formatted, " model_usage ")
		if !ok {
			t.Fatalf("formatted line missing \" model_usage \": %q", formatted)
		}
		fields := strings.Fields(prefix)
		if len(fields) < 2 {
			t.Fatalf("prefix %q has fewer than 2 fields", prefix)
		}
		ts := fields[len(fields)-2] + " " + fields[len(fields)-1]
		if _, err := time.ParseInLocation("2006/01/02 15:04:05", ts, time.Local); err != nil {
			t.Errorf("timestamp before \" model_usage \" failed to parse (%q from %q): %v", ts, formatted, err)
		}
	}
}
