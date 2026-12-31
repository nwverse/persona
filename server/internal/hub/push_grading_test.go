//go:build !hub_shard || hub_push

package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
)

func TestSourceSyncP1HeldAndCriticalP0PassesNotifyRequest(t *testing.T) {
	h, apns := gradingHub(t)
	if err := h.push.SetGrading(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	health := connectorwire.SyncHealth{Subject: "account", State: connectorwire.SyncReconnect, FailureSince: at, Sustained: true}
	source := connectorwire.SyncIncident{Source: "mail", Category: connectorwire.SyncCategoryMail, Health: health, BlocksInbox: true}
	attempts := gradingAttempts(h)
	for _, alert := range connectorwire.SyncNotices([]connectorwire.SyncIncident{source}, at.Add(time.Hour), true) {
		n := assistantwire.Notification{ID: alert.ID(), Kind: assistantwire.NotifyPush, Level: string(alert.Level),
			RelatedKey: alert.RelatedKey(), Title: "Source sync", Body: "Reconnect mail in Settings"}
		res := gradingNotifyBusCall(t, h, n)
		if n.Level == assistantwire.LevelP1 && (res["held"] != true || res["reason"] != interceptReasonP1) {
			t.Errorf("P1 bypassed grading: %v", res)
		}
		if n.Level == assistantwire.LevelP0 && res["held"] == true {
			t.Errorf("critical P0 was held: %v", res)
		}
	}
	if *attempts != 1 || len(heldPushes(t, h)) != 1 {
		t.Fatalf("got %d phone pushes and %d held, want one each", *attempts, len(heldPushes(t, h)))
	}
	apns.calls(t, 1)
}

// The owner switch, both routes, both hellos and delivery must agree even
// when a rollback mirror is missing, stale or present on its own.
func TestPushGradingDefaultEnabledAndExplicitPreserved(t *testing.T) {
	ctx := context.Background()

	getRoute := func(t *testing.T, h *Hub, path string) bool {
		t.Helper()
		mux := http.NewServeMux()
		h.pushGradingRoutes(mux)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body.String())
		}
		var out struct {
			Enabled bool `json:"enabled"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("GET %s decode: %v", path, err)
		}
		return out.Enabled
	}

	for _, tc := range []struct {
		name, base, mirror string
		on                 bool
	}{
		{"untouched", "", "", true},
		{"mirror alone", "", "false", true},
		{"version only", `{"version":1}`, "", true},
		{"omitted", `{"version":1}`, "false", true},
		{"null", `{"version":1,"enabled":null}`, "false", true},
		{"off", `{"version":1,"enabled":false}`, "true", false},
		{"on", `{"version":1,"enabled":true}`, "false", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newGradingStore()
			for key, raw := range map[string]string{pushGradingBaseSettingKey: tc.base, gradingSwitchMirrorKey: tc.mirror} {
				if raw != "" {
					store.vals[key] = []byte(raw)
				}
			}
			h := testPush(&Hub{}, withStore(store))
			for _, path := range []string{"/api/v1/push/ln-mode", "/api/v1/push/grading"} {
				if got := getRoute(t, h, path); got != tc.on {
					t.Fatalf("GET %s = %v, want %v", path, got, tc.on)
				}
			}
			if h.hello().PushGrading != tc.on {
				t.Fatal("client hello disagrees with the switch")
			}
			if hello, _ := (assistantLink{h}).Hello(ctx); hello.QuietPush != tc.on || (hello.PushGradingCards != nil) != tc.on {
				t.Fatalf("manager Hello = {QuietPush:%v Cards:%+v}, want grading %v", hello.QuietPush, hello.PushGradingCards, tc.on)
			}
			store.mu.Lock()
			defer store.mu.Unlock()
			if string(store.vals[pushGradingBaseSettingKey]) != tc.base || string(store.vals[gradingSwitchMirrorKey]) != tc.mirror {
				t.Fatal("reading grading settings changed the base or rollback mirror")
			}
		})
	}

	t.Run("attention mode end keeps the default implicit", func(t *testing.T) {
		h, _ := gradingHub(t)
		attempts := gradingAttempts(h)
		setAttention(h, assistantwire.AttentionImmersive, 10*time.Minute, nil)
		if err := h.deliverPush(gradingNotification(assistantwire.LevelP1, "", "during")); err != nil {
			t.Fatal(err)
		}
		moveGradingClock(h, pushNow(h).Add(11*time.Minute))
		if err := h.deliverPush(gradingNotification(assistantwire.LevelP1, "", "after")); err != nil {
			t.Fatal(err)
		}
		if !h.push.GradingOn() {
			t.Fatal("pushGradingOn() = false after attention mode ended with absent row, want true")
		}
		if *attempts != 0 {
			t.Fatalf("P1 pushed after attention mode ended under default-on grading: attempts=%d, want 0", *attempts)
		}
		st := gradingStoreOf(h)
		st.mu.Lock()
		_, base := st.vals[pushGradingBaseSettingKey]
		_, mirror := st.vals[gradingSwitchMirrorKey]
		st.mu.Unlock()
		if base || mirror {
			t.Fatal("attention mode wrote a grading setting")
		}
	})
}

// parseGradingTestConfig parses and validates a push-grading config for the hub-root integration
// tests. The pure parse/merge/serialization cases live in hub/pushburst/grading_config_test.go.
func parseGradingTestConfig(t *testing.T, raw string, extension bool) pushburst.GradingConfig {
	t.Helper()
	cfg, err := pushburst.ParseConfig([]byte(raw))
	if err != nil {
		t.Fatalf("parse config: %v", err)
	}
	if err := cfg.Validate(extension); err != nil {
		t.Fatalf("validate config: %v", err)
	}
	return cfg
}
