package main

import (
	"context"
	"net/http"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func (e *engine) entries(ctx context.Context, p wire.MemoryEntriesParams) (wire.MemoryEntriesResult, error) {
	answer, err := e.answerEntries(ctx, entriesEnvelope{MemoryEntriesParams: p})
	return answer.MemoryEntriesResult, err
}

func (e *engine) forget(ctx context.Context, p ext.MemoryForgetParams) (ext.MemoryForgetResult, error) {
	return e.forgetScoped(ctx, p, "", "")
}

func (e *engine) bankID(p partition) (string, error) {
	cfg, client, _, _ := e.snapshot()
	return bankIDFor(cfg, client, p)
}

// Seed both sides of a legacy model so purge must remove its history and operations.
func seedLegacyModel(t *testing.T, ctx context.Context, e *engine, p retainRequest, query string) string {
	t.Helper()
	b, err := e.openBank(ctx, p.partition, true)
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	if err := b.drain(ctx); err != nil {
		t.Fatal(err)
	}
	m := modelRecord{ID: "model-" + digest("summary"), Scope: p.Scope, Visibility: p.Visibility, Revision: 1, Generation: b.state.Generation}
	path := b.path + "/mental-models"
	body := map[string]any{
		"id": m.ID, "name": "Summary", "source_query": query, "tags": m.tags(), "max_tokens": 512,
		"trigger": map[string]any{"tags_match": "all_strict", "mode": "full", "budget": "low", "fact_types": []string{"world", "experience"}, "exclude_mental_models": true, "refresh_after_consolidation": false},
	}
	if old, ok := b.state.Models[m.ID]; ok {
		path += "/" + m.ID + "/refresh"
		body = map[string]any{"mode": "full"}
		m.Revision = old.Revision + 1
		m.Operations = old.Operations
	}
	var response providerOperation
	if err := b.client.request(ctx, http.MethodPost, path, body, &response); err != nil {
		t.Fatal(err)
	}
	op, err := b.client.waitOperation(ctx, b.path, response.ID)
	if err != nil {
		t.Fatal(err)
	}
	m.Operations = appendOperations(m.Operations, op)
	b.state.Models[m.ID] = m
	if err := b.save(); err != nil {
		t.Fatal(err)
	}
	return m.ID
}
