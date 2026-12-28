package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settingsmeta"
)

func TestMemoryTurnDisplayDefaultOffAndPreservesExplicitChoices(t *testing.T) {
	ctx := t.Context()
	st := &memStore{}
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, st)

	get := func(svc *Service) assistantView {
		t.Helper()
		w, v := permissionSettingsRequest(t, svc, http.MethodGet, "/api/v1/assistant", svc.managerIdentity(), "full", "")
		if w.Code != http.StatusOK {
			t.Fatalf("GET /assistant: %d %s", w.Code, w.Body.String())
		}
		return v
	}

	// Unset defaults to false across HTTP profile view, settings tool, and metadata sidecar.
	if got := get(s).MemoryTurnDisplay; got {
		t.Fatal("unset memory_turn_display = true, want false")
	}
	if s.settings(ctx).MemoryTurnDisplay != nil {
		t.Fatalf("unset Settings.MemoryTurnDisplay = %v, want nil", s.settings(ctx).MemoryTurnDisplay)
	}
	toolVal, err := s.settingValue(ctx, settings.MemoryTurnDisplayKey)
	if err != nil || toolVal != "false" {
		t.Fatalf("settings tool get(%q) = (%q, %v), want (\"false\", nil)", settings.MemoryTurnDisplayKey, toolVal, err)
	}
	if metaView, ok := settingsmeta.New(true).View(); !ok {
		t.Fatal("settingsmeta sidecar disabled")
	} else {
		found := false
		for _, entry := range metaView.Entries {
			if string(entry.Key) == settings.MemoryTurnDisplayKey {
				found = true
				if entry.Default != "bool:false" {
					t.Fatalf("settingsmeta default for %s = %q, want bool:false", settings.MemoryTurnDisplayKey, entry.Default)
				}
			}
		}
		if !found {
			t.Fatalf("settingsmeta missing %s", settings.MemoryTurnDisplayKey)
		}
	}

	// Explicit true persists across reloads and is preserved by unrelated PUTs.
	w, view := permissionSettingsRequest(t, s, http.MethodPut, "/api/v1/assistant", s.managerIdentity(), "full", `{"memory_turn_display":true}`)
	if w.Code != http.StatusOK || !view.MemoryTurnDisplay || !get(s).MemoryTurnDisplay {
		t.Fatalf("PUT true: code=%d view=%v get=%v", w.Code, view.MemoryTurnDisplay, get(s).MemoryTurnDisplay)
	}
	if w, view = permissionSettingsRequest(t, s, http.MethodPut, "/api/v1/assistant", s.managerIdentity(), "full", `{"recent_task_chats":true}`); w.Code != http.StatusOK || !view.MemoryTurnDisplay {
		t.Fatalf("unrelated PUT cleared explicit true: code=%d view=%v", w.Code, view.MemoryTurnDisplay)
	}
	reloadedTrue := newServiceOn(t, f, st)
	if !get(reloadedTrue).MemoryTurnDisplay {
		t.Fatal("reloaded service lost explicit memory_turn_display=true")
	}
	if ptr := reloadedTrue.settings(ctx).MemoryTurnDisplay; ptr == nil || !*ptr {
		t.Fatalf("reloaded stored pointer = %v, want &true", ptr)
	}

	// Explicit false persists across reloads as a stored false (distinct from nil).
	w, view = permissionSettingsRequest(t, reloadedTrue, http.MethodPut, "/api/v1/assistant", reloadedTrue.managerIdentity(), "full", `{"memory_turn_display":false}`)
	if w.Code != http.StatusOK || view.MemoryTurnDisplay || get(reloadedTrue).MemoryTurnDisplay {
		t.Fatalf("PUT false: code=%d view=%v get=%v", w.Code, view.MemoryTurnDisplay, get(reloadedTrue).MemoryTurnDisplay)
	}
	reloadedFalse := newServiceOn(t, f, st)
	if get(reloadedFalse).MemoryTurnDisplay {
		t.Fatal("reloaded service returned true after explicit false")
	}
	if ptr := reloadedFalse.settings(ctx).MemoryTurnDisplay; ptr == nil || *ptr {
		t.Fatalf("reloaded stored pointer = %v, want &false", ptr)
	}
}

func (s *Service) settingValue(ctx context.Context, key string) (string, error) {
	for _, entry := range s.ownSettings(ctx) {
		if entry.Key == key && entry.get != nil {
			return entry.get(ctx)
		}
	}
	raw, err := json.Marshal(key)
	return string(raw), err
}
