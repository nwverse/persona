package startplantest

import (
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// captureStart answers session.start and keeps what the node was asked to start.
func captureStart(got *map[string]any) func(string, map[string]any) (any, error) {
	return func(method string, p map[string]any) (any, error) {
		if method == "session.start" {
			*got = p
			return map[string]any{"session": proto.Session{SessionID: "s1", Starting: true}}, nil
		}
		return map[string]any{}, nil
	}
}

// PickedModel verifies that the model picked in "New agent" reaches the node's start (it used to be dropped with the
// request's other unknown keys).
func PickedModel(t *testing.T, setup WithNode) {
	var got map[string]any
	post := setup(t, captureStart(&got))
	w := post(`{"machine_id":"box","cwd":"/code","launcher":"claude","model":"gateway/model-a","effort":"high"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got["model"] != "gateway/model-a" || got["effort"] != "high" || got["launcher"] != "claude" || got["model_fingerprint"] == nil {
		t.Fatalf("node got %+v", got)
	}
}

// ReadonlyUnderFullAccess takes a Hub whose global default is Full access. A read-only start used to be refused there
// with 502, because its plan continued in Full access. The first body is what the ATS extension sends for a read-only
// task, the second for a writable one.
func ReadonlyUnderFullAccess(t *testing.T, setup WithNode) {
	for _, tc := range []struct {
		name, body, mode string
		then, readonly   any
	}{
		{"ATS read-only", `"tab_name":"ATS · Check the project","capability":"readonly","permission_mode":"plan"`, proto.ModePlan, "default", true},
		{"ATS writable", `"tab_name":"ATS · Fix the project","permission_mode":"acceptEdits"`, "acceptEdits", nil, nil},
		{"full access plan", `"capability":"full","permission_mode":"plan"`, proto.ModePlan, proto.ModeBypass, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got map[string]any
			post := setup(t, captureStart(&got))
			w := post(`{"machine_id":"box","cwd":"/code","agent_type":"claude","launcher":"claude","prompt":"Check the project","async":true,` + tc.body + `}`)
			if w.Code != http.StatusOK {
				t.Fatalf("start: %d %s", w.Code, w.Body)
			}
			if got["permission_mode"] != tc.mode || got["plan_then"] != tc.then || got["enforce_readonly"] != tc.readonly {
				t.Fatalf("node got permission_mode=%v plan_then=%v enforce_readonly=%v", got["permission_mode"], got["plan_then"], got["enforce_readonly"])
			}
		})
	}
}
