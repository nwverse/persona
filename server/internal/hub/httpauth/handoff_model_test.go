package httpauth_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

// An older manager would start the hand-off on its default model without a word.
func TestGuardHandoffModel(t *testing.T) {
	for _, tc := range []struct {
		name, body    string
		capable, pass bool
	}{
		{"older manager, nothing picked", `{"text":"look","client_id":"c"}`, false, true},
		{"older manager, null model", `{"text":"look","model":null}`, false, true},
		{"older manager, empty model", `{"text":"look","model":""}`, false, true},
		{"older manager, blank model", `{"text":"look","model":"   "}`, false, true},
		{"older manager, nested session model", `{"text":"look","session":{"model":"opus"}}`, false, true},
		{"older manager, a model", `{"text":"look","model":"test"}`, false, false},
		{"older manager, a computer", `{"text":"look","machine_id":"desk"}`, false, false},
		{"older manager, mistyped numeric model", `{"text":"look","model":123}`, false, false},
		{"older manager, mistyped bool tier", `{"text":"look","tier":true}`, false, false},
		{"older manager, mistyped false effort", `{"text":"look","effort":false}`, false, false},
		{"older manager, mistyped object machine_id", `{"text":"look","machine_id":{}}`, false, false},
		{"older manager, mistyped array launcher", `{"text":"look","launcher":[]}`, false, false},
		{"older manager, mistyped runtime", `{"text":"look","runtime":0}`, false, false},
		{"older manager, mistyped channel", `{"text":"look","channel":1}`, false, false},
		{"older manager, mistyped service_tier", `{"text":"look","service_tier":true}`, false, false},
		{"older manager, case-variant mistyped model", `{"text":"look","Model":123}`, false, false},
		{"older manager, duplicate model followed by null", `{"text":"look","model":"opus","model":null}`, false, false},
		{"older manager, a malformed body", `{"text":`, false, true},
		{"capable manager, a preset", `{"text":"look","tier":"review"}`, true, true},
		{"capable manager, mistyped model passes through", `{"text":"look","model":123}`, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/api/v1/inbox/x/handoff/queue", bytes.NewBufferString(tc.body))
			w := httptest.NewRecorder()
			if got := httpauth.GuardHandoffModel(w, r, tc.capable); got != tc.pass {
				t.Fatalf("passed %t: %d %s", got, w.Code, w.Body)
			}
			if tc.pass {
				if raw, err := io.ReadAll(r.Body); err != nil || string(raw) != tc.body {
					t.Fatalf("the manager gets %q, %v", raw, err)
				}
				return
			}
			var out map[string]any
			_ = json.Unmarshal(w.Body.Bytes(), &out)
			if w.Code != http.StatusNotImplemented || out["code"] != "inbox_handoff_model_unsupported" {
				t.Fatalf("refusal: %d %v", w.Code, out)
			}
		})
	}
}
