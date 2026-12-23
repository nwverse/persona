package deviceprefshttp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/deviceprefshttp"
)

const testTarget = devicewire.DevicePrefTargetID("0123456789abcdef01234567")

type stubHost struct {
	allowFull *bool
	targets   func() assistantwire.DevicePrefTargets
	relay     func(context.Context, json.RawMessage) (assistantwire.DevicePrefReply, error)
}

func (s stubHost) IsFull(*http.Request) bool                 { return *s.allowFull }
func (s stubHost) Targets() assistantwire.DevicePrefTargets  { return s.targets() }
func (s stubHost) Relay(ctx context.Context, raw json.RawMessage) (assistantwire.DevicePrefReply, error) {
	return s.relay(ctx, raw)
}
func (s stubHost) Logf(string, ...any) {}

func TestDevicePrefsHTTPRoutes(t *testing.T) {
	var allowFull bool
	var relayedCalls []assistantwire.DevicePrefCall
	mux := http.NewServeMux()
	deviceprefshttp.RegisterRoutes(mux, stubHost{
		allowFull: &allowFull,
		targets: func() assistantwire.DevicePrefTargets {
			return assistantwire.DevicePrefTargets{
				Targets: []assistantwire.DevicePrefTarget{{ID: testTarget, Kind: devicewire.DevicePrefClientKindBrowser}},
			}
		},
		relay: func(_ context.Context, raw json.RawMessage) (assistantwire.DevicePrefReply, error) {
			var call assistantwire.DevicePrefCall
			if err := json.Unmarshal(raw, &call); err != nil {
				return assistantwire.DevicePrefReply{}, err
			}
			relayedCalls = append(relayedCalls, call)
			if call.Query.Change == nil {
				return assistantwire.DevicePrefReply{
					DevicePrefResult: devicewire.DevicePrefResult{Status: devicewire.DevicePrefStatusOk, Value: devicewire.DevicePrefValueOff, Default: devicewire.DevicePrefValueOff},
					Target:           assistantwire.DevicePrefTarget{ID: testTarget, Kind: devicewire.DevicePrefClientKindBrowser},
				}, nil
			}
			return assistantwire.DevicePrefReply{
				DevicePrefResult: devicewire.DevicePrefResult{Status: devicewire.DevicePrefStatusOk, Value: call.Query.Change.After},
				Target:           assistantwire.DevicePrefTarget{ID: testTarget, Kind: devicewire.DevicePrefClientKindBrowser},
			}, nil
		},
	})

	// Non-full caller must fail closed on both GET and POST.
	allowFull = false
	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodGet, "/api/v1/settings/device-prefs", ""},
		{http.MethodPost, "/api/v1/settings/device-prefs", `{"action":"get","target":"0123456789abcdef01234567","key":"device.theme"}`},
	} {
		req := httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(tc.body))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s %s non-full = %d, want 403", tc.method, tc.path, rec.Code)
		}
	}

	// Full owner can list with optional query filter.
	allowFull = true
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/settings/device-prefs?query=staged_new_agent", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET list = %d %s", rec.Code, rec.Body.String())
	}
	var list struct {
		Settings []devicewire.DevicePrefOption    `json:"settings"`
		Targets  []assistantwire.DevicePrefTarget `json:"targets"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Settings) != 1 || list.Settings[0].Key != devicewire.DevicePrefKeyDeviceLabsStagedNewAgent || len(list.Targets) != 1 {
		t.Fatalf("unexpected list response: %+v", list)
	}

	// Protected safety setting (confirm_outward_actions) must be refused with 403.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/settings/device-prefs",
		bytes.NewBufferString(`{"action":"set","target":"0123456789abcdef01234567","key":"device.confirm_outward_actions","before":"on","value":"off"}`)))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("protected key write = %d %s, want 403", rec.Code, rec.Body.String())
	}
	if len(relayedCalls) != 0 {
		t.Fatalf("protected write must not relay: %+v", relayedCalls)
	}

	// Gesture-only key returns user_gesture_required without relaying.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/settings/device-prefs",
		bytes.NewBufferString(`{"action":"set","target":"0123456789abcdef01234567","key":"device.pwa_install","before":"off","value":"on"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("gesture key = %d %s", rec.Code, rec.Body.String())
	}
	var gestureReply assistantwire.DevicePrefReply
	if err := json.Unmarshal(rec.Body.Bytes(), &gestureReply); err != nil || gestureReply.Status != devicewire.DevicePrefStatusUserGestureRequired {
		t.Fatalf("gesture reply = %+v (%v)", gestureReply, err)
	}

	// Valid set relays CAS change and returns confirmed value.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/settings/device-prefs",
		bytes.NewBufferString(`{"action":"set","target":"0123456789abcdef01234567","key":"device.labs.staged_new_agent","before":"off","value":"on"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("set staged_new_agent = %d %s", rec.Code, rec.Body.String())
	}
	var setReply assistantwire.DevicePrefReply
	if err := json.Unmarshal(rec.Body.Bytes(), &setReply); err != nil || setReply.Status != devicewire.DevicePrefStatusOk || setReply.Value != devicewire.DevicePrefValueOn {
		t.Fatalf("set reply = %+v (%v)", setReply, err)
	}

	// Missing before on set fails closed with 400.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/settings/device-prefs",
		bytes.NewBufferString(`{"action":"set","target":"0123456789abcdef01234567","key":"device.labs.staged_new_agent","value":"on"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing before = %d, want 400", rec.Code)
	}
}
