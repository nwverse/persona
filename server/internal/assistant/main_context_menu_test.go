//go:build !assistant_shard || assistant_cards_views

package assistant

import (
	"net/http"
	"testing"
)

func TestMainContextMenuSettings(t *testing.T) {
	s, _, _ := briefService(t, "Main chat menu")
	manager := s.managerIdentity()
	check := func(want bool) {
		t.Helper()
		w, state := permissionSettingsRequest(t, s, "GET", "/api/v1/assistant", manager, "full", "")
		if w.Code != http.StatusOK || state.MainContextMenu != want {
			t.Fatalf("GET returned %d and main_context_menu=%t, want %t", w.Code, state.MainContextMenu, want)
		}
	}
	put := func(target, body string, want int) {
		t.Helper()
		w, _ := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", target, "full", body)
		if w.Code != want {
			t.Fatalf("PUT %s returned %d, want %d", body, w.Code, want)
		}
	}
	check(false)
	put("", `{"main_context_menu":true}`, http.StatusBadRequest)
	put(manager, `{"main_context_menu":true,"expected_main_context_menu":false}`, http.StatusOK)
	put(manager, `{"main_context_menu":false,"expected_main_context_menu":false}`, http.StatusConflict)
	check(true)
	put(manager, `{"main_context_menu":false,"expected_main_context_menu":true}`, http.StatusOK)
	check(false)
}
