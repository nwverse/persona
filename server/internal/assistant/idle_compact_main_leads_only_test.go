//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The new switch defaults off: the effective Settings view, the settings tool and the node policy all read false.
func TestIdleCompactMainLeadsOnlyDefaultsOff(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	ctx := context.Background()
	if idleAutoCompactMainLeadsOnlyOf(s.settings(ctx)) {
		t.Fatal("main/leads-only must default off")
	}
	tool := settingsToolAs(ctx, s, "c1")
	if got, isErr := tool(`{"action":"get","key":"assistant.idle_auto_compact_main_leads_only"}`); isErr || got != "false" {
		t.Fatalf("tool default: got %q err=%v want false", got, isErr)
	}
	if p := s.agyIdleCompactionPolicy(ctx, s.settings(ctx)); p.AssistantMainLeadsOnly {
		t.Fatalf("node policy must default the flag off: %+v", p)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant", nil))
	var view map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view["idle_auto_compact_main_leads_only"] != false {
		t.Fatalf("API view default = %v, want false", view["idle_auto_compact_main_leads_only"])
	}
}

// PUT and the settings tool persist the switch and carry it into the node.configure policy; an invalid value is refused.
func TestIdleCompactMainLeadsOnlyWriteAndPolicy(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t, newFakeHub().withMachine())
	tool := settingsToolAs(ctx, s, "c1")

	if out, isErr := tool(`{"action":"set","key":"assistant.idle_auto_compact_main_leads_only","value":"yes"}`); !isErr || strings.TrimSpace(out) == "" {
		t.Fatalf("non-bool must be rejected: %q err=%v", out, isErr)
	}
	if out, isErr := tool(`{"action":"set","key":"assistant.idle_auto_compact_main_leads_only","value":null}`); !isErr || strings.TrimSpace(out) == "" {
		t.Fatalf("null must be rejected: %q err=%v", out, isErr)
	}
	if len(s.pendingQuestions()) != 0 {
		t.Fatal("invalid value created an approval card")
	}

	// The first valid write goes through the owner approval card like other bool settings.
	go func() {
		q, ok := awaitCard(s)
		if !ok {
			return
		}
		allowed := true
		answer, _ := json.Marshal(map[string]any{"Allow": &allowed})
		if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: q.ID, Answer: answer}); err != nil {
			t.Errorf("approve: %v", err)
		}
	}()
	if out, isErr := tool(`{"action":"set","key":"assistant.idle_auto_compact_main_leads_only","value":true}`); isErr || !strings.Contains(out, "saved") && !strings.Contains(out, "保存") {
		t.Fatalf("approved enable: %q err=%v", out, isErr)
	}
	if got, _ := tool(`{"action":"get","key":"assistant.idle_auto_compact_main_leads_only"}`); got != "true" {
		t.Fatalf("persisted value = %q, want true", got)
	}
	if p := s.agyIdleCompactionPolicy(ctx, s.settings(ctx)); !p.AssistantMainLeadsOnly {
		t.Fatalf("node policy did not carry the flag: %+v", p)
	}

	// A plain PUT to the profile endpoint accepts the same field and the view reports it in effect.
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/assistant",
		strings.NewReader(`{"idle_auto_compact_main_leads_only":false}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT disable: %d %s", rec.Code, rec.Body.String())
	}
	var view map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view["idle_auto_compact_main_leads_only"] != false {
		t.Fatalf("PUT view = %v, want false", view["idle_auto_compact_main_leads_only"])
	}
	if p := s.agyIdleCompactionPolicy(ctx, s.settings(ctx)); p.AssistantMainLeadsOnly {
		t.Fatalf("node policy still carried the flag after PUT disable: %+v", p)
	}
}

// The policy JSON on the wire keeps the field omitempty so an older manager's shape stays byte-compatible.
func TestIdleCompactMainLeadsOnlyWireShape(t *testing.T) {
	off := assistantwire.AgyIdleCompaction{Enabled: true}
	raw, err := json.Marshal(off)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "assistant_main_leads_only") {
		t.Fatalf("default policy must omit the new field: %s", raw)
	}
	on := off
	on.AssistantMainLeadsOnly = true
	raw, err = json.Marshal(on)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"assistant_main_leads_only":true`) {
		t.Fatalf("enabled policy must carry the field: %s", raw)
	}
	// An older node reading the field simply sees false; Normalize preserves it either way.
	var decoded assistantwire.AgyIdleCompaction
	if err := json.Unmarshal([]byte(`{"enabled":true}`), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.AssistantMainLeadsOnly {
		t.Fatal("missing field must decode as false")
	}
}
