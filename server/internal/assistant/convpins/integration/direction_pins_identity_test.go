package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

const directionPinsPath = "/api/v1/model-config/direction-pins"

func seedDirectionPin(t *testing.T, store *repositorystore.Store, key string) {
	t.Helper()
	raw := map[string]any{key: map[string]any{
		"direction_id": key, "provider": "launcher.claude", "model": "sonnet", "effort": "high",
	}}
	g.Put(t, store, "assistant.direction_model_pins", raw)
}

func pinList(t *testing.T, svc *assistant.Service) []map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, directionPinsPath, nil)
	req.Header.Set(w.RoleHeader, "full")
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("list pins: %d %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Pins []map[string]any `json:"pins"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body.Pins
}

func deletePin(t *testing.T, svc *assistant.Service, direction string) int {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, directionPinsPath+"/"+direction, nil)
	req.Header.Set(w.RoleHeader, "full")
	svc.ServeHTTP(rec, req)
	return rec.Code
}

func storedPins(t *testing.T, store *repositorystore.Store) map[string]json.RawMessage {
	t.Helper()
	var raw map[string]json.RawMessage
	found, err := store.Setting(context.Background(), "assistant.direction_model_pins", &raw)
	if err != nil || !found {
		t.Fatalf("read pins: found=%v err=%v", found, err)
	}
	return raw
}

// Class 1: before handoff the pin key and its wire direction are the same conversation id.
func TestDirectionModelPinStableBeforeTakeover(t *testing.T) {
	store, observer, _ := postgres(t)
	seedSessionProfile(t, store, "x")
	seedDirectionPin(t, store, "x")
	svc, _ := sessionPGService(t, store)
	ensureSeat(t, observer, "x")

	pins := pinList(t, svc)
	if len(pins) != 1 || pins[0]["direction_id"] != "x" {
		t.Fatalf("pins = %v, want one x", pins)
	}
	if got := storedPins(t, store); len(got) != 1 || got["x"] == nil {
		t.Fatalf("stored keys = %v, want x", got)
	}
}

// Class 2: after x hands to y the stored fixed-key pin is listed for y and deleting it through y removes it.
func TestDirectionModelPinSurvivesTakeover(t *testing.T) {
	store, observer, _ := postgres(t)
	seedSessionProfile(t, store, "x")
	seedDirectionPin(t, store, "x")
	svc, _ := sessionPGService(t, store)
	ensureSeat(t, observer, "x")
	handOverExisting(t, observer, "x", "y", "x")
	seedSessionProfile(t, store, "y")
	svc, _ = sessionPGService(t, store)

	pins := pinList(t, svc)
	if len(pins) != 1 || pins[0]["direction_id"] != "y" {
		t.Fatalf("pins after takeover = %v, want y", pins)
	}
	if code := deletePin(t, svc, "y"); code != http.StatusOK {
		t.Fatalf("delete through y: %d", code)
	}
	if got := storedPins(t, store); len(got) != 0 {
		t.Fatalf("pin under fixed x not removed: %v", got)
	}
}

// Class 3: x leading a new direction does not read or delete y's pin.
func TestDirectionModelPinSameNameDifferentDirection(t *testing.T) {
	store, observer, _ := postgres(t)
	seedSessionProfile(t, store, "x")
	seedDirectionPin(t, store, "x")
	svc, _ := sessionPGService(t, store)
	ensureSeat(t, observer, "x")
	handOverExisting(t, observer, "x", "y", "x", "x")
	seedSessionProfile(t, store, "y", "x")
	svc, _ = sessionPGService(t, store)

	if pins := pinList(t, svc); len(pins) != 1 || pins[0]["direction_id"] != "y" {
		t.Fatalf("pins = %v, want only y", pins)
	}
	if code := deletePin(t, svc, "x"); code != http.StatusBadRequest && code != http.StatusOK {
		t.Fatalf("delete through new x seat: %d", code)
	}
	got := storedPins(t, store)
	if len(got) != 1 || got["x"] == nil {
		t.Fatalf("y's pin must survive x deleting its new direction: %v", got)
	}
}

// The handoff of today records no takeover: the replacement leads under its own id, and the pin is there for it.
func TestDirectionModelPinSurvivesTodaysHandoff(t *testing.T) {
	store, observer, _ := postgres(t)
	seedSessionProfile(t, store, "dir-a")
	seedDirectionPin(t, store, "dir-a")
	svc, _ := newHandoffService(t, store, idleAssistant("main-0001"), idleAssistant("dir-a"), idleAssistant("dir-b"))
	if pins := pinList(t, svc); len(pins) != 1 || pins[0]["direction_id"] != "dir-a" {
		t.Fatalf("pins before = %v, want dir-a", pins)
	}
	postHandoff(t, svc, "dir-a", w.DirectionHandoffRequest{TargetConversationID: "dir-b"}, http.StatusOK)

	var takeovers int
	if err := observer.QueryRow(t.Context(), `SELECT count(*) FROM assistant_direction_successions`).Scan(&takeovers); err != nil || takeovers != 0 {
		t.Fatalf("takeovers = %d (%v): the pin is found under the direction's own id now, and must no longer be moved", takeovers, err)
	}
	pins := pinList(t, svc)
	if len(pins) != 1 || pins[0]["direction_id"] != "dir-b" || pins[0]["model"] != "sonnet" {
		t.Fatalf("pins after = %v, want dir-b's", pins)
	}
	if got := storedPins(t, store); len(got) != 1 || got["dir-b"] == nil {
		t.Fatalf("stored keys = %v, want dir-b", got)
	}
	if code := deletePin(t, svc, "dir-b"); code != http.StatusOK || len(storedPins(t, store)) != 0 {
		t.Fatalf("delete through the new lead: %d", code)
	}
}
