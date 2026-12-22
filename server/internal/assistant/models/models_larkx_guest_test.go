package models

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestLarkxGuestRequiresClaudeCode(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := context.Background()
	f.hello.Models.AI.API = "messages"
	f.hello.Models.AI.BaseURL = "https://legacy.example.invalid/v1"
	f.hello.Models.AI.Model = "legacy-model"
	f.hello.Models.AI.ReasoningEffort = "low"
	f.mu.Lock()
	f.zshrc = map[string][]proto.Launcher{"server": {
		{Name: "claude", Source: "builtin"},
		{Name: "cc-wrapper", Source: "zshrc"},
		{Name: "cx", Agent: "codex", Source: "zshrc"},
		{Name: "agy", Agent: "agy", Source: "agy", Assistant: true, GuestIsolation: true},
	}}
	f.mu.Unlock()
	putLaunchers(t, s,
		withFreshGatewayCatalogL1(t, apiProviderL1(t, s, "msgs", "messages")),
		withFreshGatewayCatalogL1(t, apiProviderL1(t, s, "resp", "responses")),
		withFreshGatewayCatalogL1(t, StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "codex-gw", Agent: "codex", BaseURL: "https://gw.example.invalid/v1", Model: "gpt"}}),
	)
	l := s.RequestCtxLang(ctx)
	claudeOnly := i18n.T(l, "assistant-models.err_larkx_guest_claude_only")

	p := purposeOf(t, s, PurposeLarkxGuest)
	for _, id := range []string{"launcher.claude", "launcher.cc-wrapper", "launcher.msgs"} {
		if !slices.Contains(p.ProviderIDs, id) {
			t.Fatalf("%s not offered for larkx.guest: %v", id, p.ProviderIDs)
		}
	}
	for _, id := range []string{"launcher.agy", "launcher.cx", "launcher.codex-gw", "launcher.resp", "legacy.ai"} {
		if slices.Contains(p.ProviderIDs, id) {
			t.Fatalf("%s unexpectedly offered for larkx.guest: %v", id, p.ProviderIDs)
		}
	}

	for _, provider := range []string{"launcher.agy", "launcher.cx", "launcher.codex-gw", "launcher.resp", "legacy.ai"} {
		for _, method := range []string{http.MethodPut, http.MethodPatch} {
			w := modelRequest(s, method, PurposeLarkxGuest, fmt.Sprintf(`{"revision":0,"provider":%q}`, provider))
			if w.Code != http.StatusBadRequest || errorOfL1(t, w.Body.Bytes()) != claudeOnly {
				t.Fatalf("%s %s: %d %s; want 400 %q", method, provider, w.Code, w.Body.String(), claudeOnly)
			}
		}
		if _, _, err := s.PrepareGroupSetting(ctx, PurposeLarkxGuest, json.RawMessage(fmt.Sprintf(`{"provider":%q}`, provider))); err == nil || i18n.Localize(err, l) != claudeOnly {
			t.Fatalf("PrepareGroupSetting(%s) err = %v, want %q", provider, err, claudeOnly)
		}
	}
	if r := modelRecordOf(t, s, PurposeLarkxGuest); r.Revision != 0 || r.Binding != (assistantwire.ModelBinding{}) {
		t.Fatalf("a refused save was stored: %+v", r)
	}

	// Incompatible fallback entries on larkx.guest are also refused with the same clear error.
	for _, fallbackProvider := range []string{"launcher.agy", "launcher.cx"} {
		w := modelRequest(s, http.MethodPut, PurposeLarkxGuest, fmt.Sprintf(`{"revision":0,"provider":"launcher.claude","fallbacks":[{"provider":%q}]}`, fallbackProvider))
		if w.Code != http.StatusBadRequest || errorOfL1(t, w.Body.Bytes()) != claudeOnly {
			t.Fatalf("PUT larkx.guest fallback %s: %d %s; want 400 %q", fallbackProvider, w.Code, w.Body.String(), claudeOnly)
		}
	}

	// Valid Claude Code launchers, Messages API connections, Claude fallbacks, and reset to inheritance succeed.
	if w := modelRequest(s, http.MethodPut, PurposeLarkxGuest, `{"revision":0,"provider":"launcher.cc-wrapper","model":"claude-sonnet-4-5","fallbacks":[{"provider":"launcher.claude"}]}`); w.Code != http.StatusOK {
		t.Fatalf("PUT Claude Code launcher: %d %s", w.Code, w.Body.String())
	}
	if w := modelRequest(s, http.MethodPut, PurposeLarkxGuest, `{"revision":1,"provider":"launcher.msgs"}`); w.Code != http.StatusOK {
		t.Fatalf("PUT Messages API connection: %d %s", w.Code, w.Body.String())
	}
	if w := modelRequest(s, http.MethodPut, PurposeLarkxGuest, `{"revision":2,"provider":null}`); w.Code != http.StatusOK {
		t.Fatalf("PUT reset to inheritance: %d %s", w.Code, w.Body.String())
	}
	if _, _, err := s.PrepareGroupSetting(ctx, PurposeLarkxGuest, json.RawMessage(`{"provider":"launcher.cc-wrapper"}`)); err != nil {
		t.Fatalf("PrepareGroupSetting(launcher.cc-wrapper) unexpected err: %v", err)
	}

	// Inheriting Codex from assistant: a model-only PATCH is refused until a Claude Code launcher is chosen.
	setModel(t, s, "assistant", assistantwire.ModelBinding{Provider: "launcher.cx"})
	if w := modelRequest(s, http.MethodPatch, PurposeLarkxGuest, `{"revision":3,"model":"claude-sonnet-4-5"}`); w.Code != http.StatusBadRequest || errorOfL1(t, w.Body.Bytes()) != claudeOnly {
		t.Fatalf("PATCH model while inheriting Codex: %d %s; want 400 %q", w.Code, w.Body.String(), claudeOnly)
	}
	if w := modelRequest(s, http.MethodPatch, PurposeLarkxGuest, `{"revision":3,"provider":"launcher.claude"}`); w.Code != http.StatusOK {
		t.Fatalf("PATCH explicit Claude while assistant stays on Codex: %d %s", w.Code, w.Body.String())
	}
}
