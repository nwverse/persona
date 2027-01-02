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
		{"older manager, a model", `{"text":"look","model":"test"}`, false, false},
		{"older manager, a computer", `{"text":"look","machine_id":"desk"}`, false, false},
		{"older manager, a malformed body", `{"text":`, false, true},
		{"capable manager, a preset", `{"text":"look","tier":"review"}`, true, true},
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
