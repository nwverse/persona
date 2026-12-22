package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func setDefaultManagerFeatures(h *Hub, features []string) {
	h.bus.mu.Lock()
	if h.bus.current == nil {
		h.bus.current = map[string]*busConn{}
	}
	h.bus.current["assistant"] = &busConn{
		presence: busPresence{
			ID:       "assistant",
			Features: slices.Clone(features),
		},
	}
	h.bus.mu.Unlock()
}

func clearDefaultManager(h *Hub) {
	h.bus.mu.Lock()
	delete(h.bus.current, "assistant")
	h.bus.mu.Unlock()
}

func TestPhoneHealthToolsFollowHealthModuleFlag(t *testing.T) {
	h := newTestHub(t)
	store := &primaryQueueStore{meshStore: newMeshStore()}
	h.store = store
	phone := connectPhoneWithOS(t, h, "iphone-1", "iPhone", "ios", "iOS",
		"phone_calendar_events",
		"phone_health_summary",
		"phone_health_samples",
		"phone_health_write_sample",
		"phone_workouts_list",
		"phone_workout_detail",
	)
	// Seed a queued health write (simulating a write enqueued before disconnect/disable) so we verify
	// it stays paused without deletion across unshaken, disabled, and disconnected windows, and delivers
	// once a manager confirms module.health is enabled.
	if _, err := store.EnqueuePhoneWrite(context.Background(), "pw_health_1", "phone_health_write_sample", json.RawMessage(`{"type":"water","value":250}`)); err != nil {
		t.Fatal(err)
	}

	hasTool := func(list []proto.Tool, name string) bool {
		return slices.ContainsFunc(list, func(tool proto.Tool) bool { return tool.Name == name })
	}
	assertHealthBlocked := func(stage, wantQueuedID string) {
		t.Helper()
		tools := h.phoneToolList()
		if !hasTool(tools, "phone_calendar_events") {
			t.Fatalf("[%s] calendar tool disappeared: %v", stage, tools)
		}
		for _, name := range []string{"phone_health_summary", "phone_health_samples", "phone_health_write_sample", "phone_workouts_list", "phone_workout_detail"} {
			if hasTool(tools, name) {
				t.Errorf("[%s] tool %s stayed listed while health must be off", stage, name)
			}
			res := h.callPhone(context.Background(), name, json.RawMessage(`{}`))
			if !res.IsError || len(res.Content) == 0 || !strings.Contains(strings.ToLower(res.Content[0].Text), "disabled") {
				t.Errorf("[%s] direct call %s = %+v, want disabled error", stage, name, res)
			}
		}
		// Queued health write must pause without being dropped or sent to phone.
		h.deliverPhoneWrites(context.Background())
		queued, err := store.QueuedPhoneWrites(context.Background())
		if err != nil || len(queued) != 1 || queued[0].ID != wantQueuedID || queued[0].State != "queued" {
			t.Fatalf("[%s] queued health write changed while off: err=%v rows=%+v", stage, err, queued)
		}
		select {
		case frame := <-phone.out:
			t.Fatalf("[%s] phone received tool_call while health was off: %s", stage, frame)
		default:
		}
	}

	// 1. Not yet handshaked (no default manager connected): fail-closed!
	assertHealthBlocked("unconnected-before-handshake", "pw_health_1")

	// 2. Connected publishing manager WITHOUT module.health: disabled!
	setDefaultManagerFeatures(h, []string{"modules", "module.voice"})
	assertHealthBlocked("connected-disabled", "pw_health_1")

	// Server health check /api/v1/health stays unaffected.
	hw := httptest.NewRecorder()
	h.routes().ServeHTTP(hw, httptest.NewRequest(http.MethodGet, "/api/v1/health", nil))
	if hw.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/health = %d %s, want 200", hw.Code, hw.Body)
	}

	// 3. Disconnect / restart window: stays fail-closed (no leak during restart)!
	clearDefaultManager(h)
	assertHealthBlocked("disconnected-during-restart", "pw_health_1")

	// 4. Reconnect publishing manager WITH module.health: tools return & paused queued write delivers without loss!
	setDefaultManagerFeatures(h, []string{"modules", "module.health"})
	toolsOn := h.phoneToolList()
	for _, name := range []string{"phone_calendar_events", "phone_health_summary", "phone_health_samples", "phone_health_write_sample", "phone_workouts_list", "phone_workout_detail"} {
		if !hasTool(toolsOn, name) {
			t.Errorf("[reconnected-enabled] tool %s missing when module.health is on", name)
		}
	}
	doneDeliver := make(chan struct{})
	go func() {
		defer close(doneDeliver)
		h.deliverPhoneWrites(context.Background())
	}()
	answerPhoneCall(t, h, phone, "phone_health_write_sample", `{"saved":true}`)
	select {
	case <-doneDeliver:
	case <-time.After(3 * time.Second):
		t.Fatal("deliverPhoneWrites did not finish after module.health enabled")
	}
	store.mu.Lock()
	gotWrites := slices.Clone(store.queued)
	store.mu.Unlock()
	if len(gotWrites) != 1 || gotWrites[0].ID != "pw_health_1" || gotWrites[0].State != "succeeded" {
		t.Fatalf("queued health write after re-enable = %+v, want pw_health_1 succeeded", gotWrites)
	}

	// 5. Switch from enabled -> disconnect -> disabled: immediately blocked on disconnect & stays blocked after reconnect!
	clearDefaultManager(h)
	if _, err := store.EnqueuePhoneWrite(context.Background(), "pw_health_2", "phone_health_write_sample", json.RawMessage(`{"type":"water","value":300}`)); err != nil {
		t.Fatal(err)
	}
	assertHealthBlocked("enabled-to-disconnected", "pw_health_2")
	setDefaultManagerFeatures(h, []string{"modules"})
	assertHealthBlocked("enabled-to-disabled", "pw_health_2")

	// 6. Older manager connected WITHOUT "modules" marker: cannot express explicit opt-in, so health stays disabled
	// while non-health phone tools (e.g. phone_calendar_events) stay available.
	setDefaultManagerFeatures(h, []string{"file_upload"})
	assertHealthBlocked("older-manager-without-modules", "pw_health_2")
}
