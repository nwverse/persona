package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// Run against the staged package or a checkout with the official dependencies installed.
func TestConversationOfficialSourceContract(t *testing.T) {
	script := os.Getenv("CONVERSATION_SCRIPT")
	if script == "" {
		script = "assets/conversations/run.mjs"
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(script), "node_modules", "@vectorize-io", "hindsight-client")); err != nil {
		t.Skip("install the optional conversation dependencies first")
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/" {
			w.WriteHeader(404)
			return
		}
		if r.URL.Path != "/v1/default/banks/example/memories/recall" {
			t.Errorf("unexpected path")
			w.WriteHeader(404)
			return
		}
		var q struct {
			Query, Budget string
			Max           int `json:"max_tokens"`
			Types         []string
		}
		if json.NewDecoder(r.Body).Decode(&q) != nil || q.Budget != "mid" || q.Max != 4096 || len(q.Types) != 3 {
			t.Errorf("recall settings changed")
		}
		src := map[string]any{"id": "raw", "document_id": "conversation:root", "chunk_id": "chunk", "type": "world", "text": "blue", "metadata": map[string]string{"project": "atlas", "conversation": "root"}}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"results": []any{
				src,
				map[string]any{"id": "no-source", "type": "world", "text": "ignored"},
				map[string]any{"id": "partial", "type": "observation", "source_fact_ids": []string{"raw", "absent"}, "text": "missing evidence"},
				map[string]any{"id": "complete", "type": "observation", "source_fact_ids": []string{"raw"}, "text": "blue again"},
			},
			"source_facts": map[string]any{"raw": src},
			"chunks":       map[string]any{"chunk": map[string]any{"text": `{"role":"user","content":"blue","timestamp":"2020-01-02T10:00:00Z"}`}},
		})
	}))
	defer s.Close()
	run := nodeRunner(script)
	in := conversationInput{Endpoint: s.URL, Bank: "example", Projects: []string{"atlas"}, Query: "color"}
	entries, err := run(context.Background(), in)
	if err != nil || len(entries) != 2 || entries[0].SourceRef != "conversation:root" || entries[0].Project != "atlas" || entries[0].UpdatedAt != "2020-01-02T10:00:00Z" || !entries[1].Observation || len(entries[1].SourceRefs) != 1 {
		t.Fatalf("source projection: %v %v", entries, err)
	}
	in.Worker = "other"
	if entries, err = run(t.Context(), in); err != nil || len(entries) != 0 {
		t.Fatal("worker received another project")
	}
	in.Worker = "atlas"
	in.Forget = []string{"root"}
	if entries, err = run(t.Context(), in); err != nil || len(entries) != 0 {
		t.Fatal("revoked document delivered")
	}
}
