package integration_test

import (
	"encoding/json"
	"net/http"
	"testing"

	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

// TestStableDirectionKeysAcrossTakeover writes the external binding, outline prompt and stop-loss directive under the
// unchanged direction id, records a handover in the real PostgreSQL registry, and checks the stored keys stay fixed
// while the API names the new lead. Runs on PostgreSQL 16.
func TestStableDirectionKeysAcrossTakeover(t *testing.T) {
	store, observer, _ := postgres(t)
	g.Put(t, store, settings.ProfileKey, map[string]any{
		"machine_id": "mac", "main": g.Main, "leaders": []string{"dir-x"}, "tasks_kernel": true,
	})
	service, _ := manager(store)

	const ref = `{"provider":"lark","container":{"kind":"chat","id":"group"},"item":{"kind":"thread","id":"topic"}}`

	// Unchanged writes use the id the direction was named with; storage and output agree.
	binding := new(g.Trace).Do(t, service, http.MethodPost, "/api/v1/assistant/external-source-bindings",
		`{"external_ref":`+ref+`,"target_kind":"direction","target_id":"dir-x"}`, http.StatusCreated)
	var created w.ExternalBinding
	if err := json.Unmarshal(binding.Body.Bytes(), &created); err != nil || string(created.TargetID) != "dir-x" {
		t.Fatalf("binding output = %s: %v", binding.Body.String(), err)
	}
	new(g.Trace).Do(t, service, http.MethodPut, "/api/v1/assistant/overview-outline/prompt-config",
		`{"scope":"dir-x","custom_instructions":"group by day","require_explicit_subject":true}`, http.StatusOK)
	new(g.Trace).Do(t, service, http.MethodPost, "/api/v1/assistant/stoploss",
		`{"scope":"direction","target":"dir-x","action":"drain","ttl_seconds":60}`, http.StatusOK)

	var bindingID, scope, target string
	if err := observer.QueryRow(t.Context(), `SELECT target_id FROM assistant_external_bindings WHERE target_kind='direction'`).Scan(&bindingID); err != nil || bindingID != "dir-x" {
		t.Fatalf("stored binding target = %q, err %v", bindingID, err)
	}
	if err := observer.QueryRow(t.Context(), `SELECT scope FROM overview_outline_prompt_config`).Scan(&scope); err != nil || scope != "dir-x" {
		t.Fatalf("stored outline scope = %q, err %v", scope, err)
	}
	if err := observer.QueryRow(t.Context(), `SELECT scope_target FROM stoploss_directives WHERE scope_kind='direction'`).Scan(&target); err != nil || target != "dir-x" {
		t.Fatalf("stored stop-loss target = %q, err %v", target, err)
	}

	// The seat handover, written exactly as PR1's takeover helper does.
	if _, err := observer.Exec(t.Context(), `WITH ended AS (
			UPDATE assistant_supervisors SET ended_at=now() WHERE conversation_id='dir-x' RETURNING seat_id
		), began AS (
			INSERT INTO assistant_supervisors(conversation_id,scope) VALUES('lead-y','direction') RETURNING seat_id
		) INSERT INTO assistant_direction_successions(seat_id,from_seat_id,direction_id)
		  SELECT began.seat_id,ended.seat_id,'dir-x' FROM began,ended`); err != nil {
		t.Fatal(err)
	}

	// A fresh service reads the registry from the seats.
	service, _ = manager(store)

	var list w.ExternalBindingList
	rec := new(g.Trace).Do(t, service, http.MethodGet, "/api/v1/assistant/external-source-bindings?target_kind=direction", "", http.StatusOK)
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Bindings) != 1 || string(list.Bindings[0].TargetID) != "lead-y" {
		t.Fatalf("binding output after takeover = %+v", list.Bindings)
	}

	prompt := new(g.Trace).Do(t, service, http.MethodGet, "/api/v1/assistant/overview-outline/prompt-config?scope=dir-x", "", http.StatusOK)
	var cfg w.OutlinePromptConfig
	if err := json.Unmarshal(prompt.Body.Bytes(), &cfg); err != nil || cfg.Scope != "lead-y" {
		t.Fatalf("prompt scope output = %q: %v", cfg.Scope, err)
	}

	sl := new(g.Trace).Do(t, service, http.MethodGet, "/api/v1/assistant/stoploss", "", http.StatusOK)
	var items struct {
		Items []struct {
			Target string `json:"target"`
			Scope  string `json:"scope"`
		} `json:"items"`
	}
	if err := json.Unmarshal(sl.Body.Bytes(), &items); err != nil || len(items.Items) != 1 || items.Items[0].Target != "lead-y" {
		t.Fatalf("stoploss output after takeover = %+v: %v", items.Items, err)
	}

	// Round-trip: save the id read back (the lead conversation) again; the stored key must stay the fixed id.
	new(g.Trace).Do(t, service, http.MethodPut, "/api/v1/assistant/overview-outline/prompt-config",
		`{"scope":"lead-y","custom_instructions":"group by day","require_explicit_subject":true}`, http.StatusOK)
	if err := observer.QueryRow(t.Context(), `SELECT scope FROM overview_outline_prompt_config`).Scan(&scope); err != nil || scope != "dir-x" {
		t.Fatalf("outline scope after lead read-save = %q, want dir-x", scope)
	}
	new(g.Trace).Do(t, service, http.MethodPost, "/api/v1/assistant/stoploss",
		`{"scope":"direction","target":"lead-y","action":"drain","ttl_seconds":60}`, http.StatusOK)
	var directives int
	if err := observer.QueryRow(t.Context(), `SELECT count(*) FROM stoploss_directives`).Scan(&directives); err != nil || directives != 2 {
		t.Fatalf("stoploss directive count = %d, want 2", directives)
	}
	if err := observer.QueryRow(t.Context(), `SELECT scope_target FROM stoploss_directives ORDER BY revision DESC LIMIT 1`).Scan(&target); err != nil || target != "dir-x" {
		t.Fatalf("stoploss target after lead read-save = %q, want dir-x", target)
	}

	// Storage never moved: the fixed id is still what rows carry.
	if err := observer.QueryRow(t.Context(), `SELECT target_id FROM assistant_external_bindings WHERE target_kind='direction'`).Scan(&bindingID); err != nil || bindingID != "dir-x" {
		t.Fatalf("binding storage moved to %q", bindingID)
	}
}
