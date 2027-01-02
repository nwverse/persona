//go:build !hub_shard || hub_push

package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/push"
)

func extGradingPrincipal(manager, ext string) *principal {
	return &principal{
		ID:        "extension:" + ext,
		Name:      ext,
		Role:      roleExtension,
		Extension: ext,
		Manager:   manager,
		Scopes:    []string{extension.ScopePushGrading},
	}
}

// Scope enforcement through the full hub routes and authorization middleware:
// push.grading is required for /api/v1/push/grading/layer and /api/v1/push/grading/preview,
// is excluded from notify and legacy every-scope / all-scope tokens, and never opens PUT /api/v1/push/grading.
func TestPushGradingLayerScopeAuthorization(t *testing.T) {
	h := newTestHub(t)
	mux := h.routes()
	tokens := extTokensOf(t, h)

	routes := []struct {
		method, path, body string
	}{
		{http.MethodGet, "/api/v1/push/grading/layer", ""},
		{http.MethodPut, "/api/v1/push/grading/layer", `{"version":1,"actions":{"P1":"hold"}}`},
		{http.MethodDelete, "/api/v1/push/grading/layer", ""},
		{http.MethodPost, "/api/v1/push/grading/preview", `{"notification":{"kind":"assistant","level":"P1"}}`},
	}

	for name, tok := range map[string]string{
		"none":         tokens.issue("ext-none", "None", nil),
		"notify-only":  tokens.issue("ext-notify", "Notify", []string{extension.ScopeNotify}),
		"legacy-every": tokens.issue("ext-every", "Every", extension.EveryScope()),
	} {
		t.Run("denied_"+name, func(t *testing.T) {
			for _, rt := range routes {
				code, body := call(t, mux, rt.method, rt.path, tok, rt.body)
				if code != http.StatusForbidden || body["code"] != "permission_denied" || body["scope"] != extension.ScopePushGrading {
					t.Fatalf("%s %s (%s): got %d %v, want 403 permission_denied scope=%s", rt.method, rt.path, name, code, body, extension.ScopePushGrading)
				}
			}
		})
	}

	granted := tokens.issue("ext-grader", "Grader", []string{extension.ScopePushGrading})
	for _, rt := range routes {
		code, body := call(t, mux, rt.method, rt.path, granted, rt.body)
		if code != http.StatusOK {
			t.Fatalf("%s %s with push.grading: got %d %v, want 200", rt.method, rt.path, code, body)
		}
	}

	// push.grading never opens the owner's switch writes.
	for _, switchPath := range []string{"/api/v1/push/grading", "/api/v1/push/ln-mode"} {
		code, body := call(t, mux, http.MethodPut, switchPath, granted, `{"enabled":true}`)
		if code != http.StatusForbidden || body["code"] != "permission_denied" {
			t.Fatalf("PUT %s with push.grading: got %d %v, want 403 permission_denied", switchPath, code, body)
		}
	}

	// Answer-only and scoped credentials are refused on all four routes.
	for _, role := range []string{roleAnswer, roleScoped} {
		p := &principal{ID: "dev-" + role, Role: role}
		for _, rt := range routes {
			code, body := gradingLayerHTTP(t, h, p, rt.method, rt.path, rt.body)
			if code != http.StatusForbidden {
				t.Fatalf("%s %s as %s: got %d %s, want 403", rt.method, rt.path, role, code, body)
			}
		}
	}

	// Full credentials can GET, DELETE, and preview, but cannot PUT an extension-owned layer.
	master := h.cfg.Token
	if code, body := call(t, mux, http.MethodPut, "/api/v1/push/grading/layer", master, `{"version":1,"actions":{"P1":"hold"}}`); code != http.StatusForbidden {
		t.Fatalf("full credential PUT layer: got %d %v, want 403", code, body)
	}
	if code, body := call(t, mux, http.MethodGet, "/api/v1/push/grading/layer", master, ""); code != http.StatusOK {
		t.Fatalf("full credential GET layer: got %d %v, want 200", code, body)
	}
	if code, body := call(t, mux, http.MethodPost, "/api/v1/push/grading/preview", master, `{"notification":{"kind":"assistant","level":"P1"}}`); code != http.StatusOK {
		t.Fatalf("full credential POST preview: got %d %v, want 200", code, body)
	}
	if code, body := call(t, mux, http.MethodDelete, "/api/v1/push/grading/layer", master, ""); code != http.StatusOK {
		t.Fatalf("full credential DELETE layer: got %d %v, want 200", code, body)
	}
}

func putVersionedLayer(t *testing.T, h *Hub, p *principal, body string) {
	t.Helper()
	code, raw := gradingLayerHTTP(t, h, p, http.MethodPut, "/api/v1/push/grading/layer", body)
	if code != http.StatusOK {
		t.Fatalf("PUT layer %s: %d %s", body, code, raw)
	}
}

// Per-manager Hello.QuietPush and Hello.PushGradingCards reflect effectiveGradingFor (covering both hub.ln_mode and
// extension layers with manager isolation), and writing, deleting, or pruning a layer refreshes connected managers via
// manager.updated without mutating hub.ln_mode.
func TestHelloQuietPushAndCardsReflectExtensionLayer(t *testing.T) {
	h := newTestHub(t)
	a := connectAssistant(t, h)
	ctx := context.Background()
	extA := extGradingPrincipal(assistantwire.AssistantID, "ext-a")

	defaultCards := &assistantwire.PushGradingCards{
		SupervisorHold:  true,
		EscalateReasons: []string{"irreversible", "visible_to_others", "only_owner_knows"},
		HoldConclusions: true,
		HoldAcceptance:  true,
		DecisionLevel:   assistantwire.LevelP0,
		ReportLevel:     assistantwire.LevelP1,
	}
	// Initially default on: both assistant and manager-b get QuietPush=true and default PushGradingCards.
	initial := h.assistantHelloFor(ctx, assistantwire.AssistantID)
	if !initial.QuietPush || !reflect.DeepEqual(initial.PushGradingCards, defaultCards) || initial.PushGrading == nil {
		t.Fatalf("initial assistant hello = %+v, want QuietPush=true with default cards and grading rules", initial)
	}
	if other := h.assistantHelloFor(ctx, "manager-b"); !other.QuietPush || !reflect.DeepEqual(other.PushGradingCards, defaultCards) {
		t.Fatalf("initial manager-b hello = %+v, want QuietPush=true and default PushGradingCards", other)
	}

	// Extension writes a layer with custom cards.* without writing hub.ln_mode.
	putVersionedLayer(t, h, extA, `{"version":1,"actions":{"P1":"push"},"notify_user":{"main":"P0"},"cards":{"supervisor_hold":false,"escalate_reasons":["irreversible"],"hold_conclusions":false,"hold_acceptance":true,"decision_level":"P1","report_level":"P2"}}`)
	var storedSwitch bool
	if found, err := gradingStoreOf(h).Setting(ctx, gradingSwitchMirrorKey, &storedSwitch); err != nil || found {
		t.Fatalf("extension layer mutated owner hub.ln_mode: found=%v err=%v", found, err)
	}

	wantCards := &assistantwire.PushGradingCards{
		SupervisorHold:  false,
		EscalateReasons: []string{"irreversible"},
		HoldConclusions: false,
		HoldAcceptance:  true,
		DecisionLevel:   assistantwire.LevelP1,
		ReportLevel:     assistantwire.LevelP2,
	}
	// Connected assistant receives the layer update over manager.updated.
	eventually(t, 5*time.Second, "assistant receives layer QuietPush and PushGradingCards", func() bool {
		hello, _ := a.bh.Hello(ctx)
		return hello.QuietPush && reflect.DeepEqual(hello.PushGradingCards, wantCards)
	})
	// Fresh handshake hello for assistant matches, while manager-b keeps default cards (does NOT inherit assistant's extension layer).
	gotAssistant := h.assistantHelloFor(ctx, assistantwire.AssistantID)
	if !gotAssistant.QuietPush || !reflect.DeepEqual(gotAssistant.PushGradingCards, wantCards) {
		t.Fatalf("assistant hello after layer PUT: QuietPush=%v cards=%+v, want true %+v", gotAssistant.QuietPush, gotAssistant.PushGradingCards, wantCards)
	}
	if got := gotAssistant.PushGrading; got == nil || got.Effective.Actions.P1 != assistantwire.PushGradingActionPush ||
		got.Effective.NotifyUser.Main != assistantwire.LevelP0 || got.Base.NotifyUser.Main != assistantwire.LevelP1 {
		t.Fatalf("assistant grading snapshot after layer PUT = %+v, want effective P1 push/main P0 with base main P1", got)
	}
	gotOther := h.assistantHelloFor(ctx, "manager-b")
	if !gotOther.QuietPush || !reflect.DeepEqual(gotOther.PushGradingCards, defaultCards) {
		t.Fatalf("manager-b hello inherited assistant layer: QuietPush=%v cards=%+v", gotOther.QuietPush, gotOther.PushGradingCards)
	}

	// Deleting the layer restores default PushGradingCards and refreshes the connected manager.
	if code, raw := gradingLayerHTTP(t, h, extA, http.MethodDelete, "/api/v1/push/grading/layer", ""); code != http.StatusOK || !strings.Contains(string(raw), `"removed":true`) {
		t.Fatalf("DELETE layer: %d %s", code, raw)
	}
	eventually(t, 5*time.Second, "assistant receives default PushGradingCards after DELETE", func() bool {
		hello, _ := a.bh.Hello(ctx)
		return hello.QuietPush && reflect.DeepEqual(hello.PushGradingCards, defaultCards)
	})
	afterDelete := h.assistantHelloFor(ctx, assistantwire.AssistantID)
	if !afterDelete.QuietPush || !reflect.DeepEqual(afterDelete.PushGradingCards, defaultCards) {
		t.Fatalf("assistant hello after DELETE: QuietPush=%v cards=%+v, want true defaultCards", afterDelete.QuietPush, afterDelete.PushGradingCards)
	}

	// Re-claim layer, then uninstall/revoke via EventReport prune: connected manager refreshes back to default cards.
	putVersionedLayer(t, h, extA, `{"version":1,"cards":{"report_level":"P2"}}`)
	eventually(t, 5*time.Second, "assistant receives re-claimed layer", func() bool {
		hello, _ := a.bh.Hello(ctx)
		return hello.QuietPush && hello.PushGradingCards != nil && hello.PushGradingCards.ReportLevel == assistantwire.LevelP2
	})
	rawDrop, _ := json.Marshal(extwire.Report{PushGradingDeclared: true})
	busEvents[extwire.EventReport](h, nil, rawDrop)
	eventually(t, 5*time.Second, "assistant receives default PushGradingCards after lifecycle prune", func() bool {
		hello, _ := a.bh.Hello(ctx)
		return hello.QuietPush && reflect.DeepEqual(hello.PushGradingCards, defaultCards)
	})
}

// The extension manager's report of who may grade pushes prunes the layer of an extension that is gone, for good, and
// leaves the owner's switch alone. A report from before the hub asked for that list prunes nothing.
func TestExtensionReportPrunesTheLayerOfAnExtensionThatIsGone(t *testing.T) {
	h, _ := gradingHub(t)
	if err := h.push.SetGrading(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	report := func(r extwire.Report) {
		t.Helper()
		raw, _ := json.Marshal(r)
		busEvents[extwire.EventReport](h, nil, raw)
		h.nodeWorkers.Wait() // the layer is reconciled in the background
	}
	layerSource := func() string {
		t.Helper()
		code, raw := gradingLayerHTTP(t, h, nil, http.MethodGet, "/api/v1/push/grading/layer", "")
		var out push.LayerResponse
		if err := json.Unmarshal(raw, &out); code != http.StatusOK || err != nil {
			t.Fatalf("GET layer: %d %s", code, raw)
		}
		if out.Layer == nil {
			return ""
		}
		return out.Layer.Source
	}
	putVersionedLayer(t, h, extGradingPrincipal(assistantwire.AssistantID, "ext-a"), `{"version":1,"actions":{"P2":"push"}}`)

	report(extwire.Report{EventsDeclared: true})
	if got := layerSource(); got != "extension:ext-a" {
		t.Fatalf("a report without PushGradingDeclared left layer %q", got)
	}
	report(extwire.Report{PushGradingDeclared: true, PushGradingExtensions: []string{"ext-a", "ext-b"}})
	if got := layerSource(); got != "extension:ext-a" {
		t.Fatalf("a report that lists ext-a left layer %q", got)
	}
	// ext-a disabled, uninstalled or without the scope: only ext-b is listed.
	report(extwire.Report{PushGradingDeclared: true, PushGradingExtensions: []string{"ext-b"}})
	if got := layerSource(); got != "" {
		t.Fatalf("ext-a is gone and its layer %q is still there", got)
	}
	if !h.push.GradingOn() {
		t.Fatal("pruning a layer changed the owner's switch")
	}

	// ext-b can claim the layer from its first revision, and a report that lists nobody prunes it too.
	code, body := gradingLayerHTTP(t, h, extGradingPrincipal(assistantwire.AssistantID, "ext-b"), http.MethodPut, "/api/v1/push/grading/layer", `{"version":1,"actions":{"P1":"silence"}}`)
	if code != http.StatusOK || !strings.Contains(string(body), `"revision":1`) {
		t.Fatalf("ext-b's claim after the prune: %d %s", code, body)
	}
	report(extwire.Report{PushGradingDeclared: true})
	if got := layerSource(); got != "" {
		t.Fatalf("no extension grades and layer %q is still there", got)
	}
}
