package integration_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolschema"
)

func TestMCPDecisionSchemaAdmission(t *testing.T) {
	current := toolschema.Fingerprint(toolschema.Portable(prompts.Tool("ask_user").InputSchema))
	old := toolschema.Fingerprint([]byte(`{"type":"object"}`))
	for _, tc := range []struct {
		name, hash, rec string
		accepted, retry bool
	}{
		{"unknown", "", "Proceed", false, false},
		{"current", current, "Proceed", false, false},
		{"stale", old, "Proceed", true, false},
		{"required", old, "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newEvidenceFixture(t, nil, "")
			args := map[string]any{"why_owner": "priority", "wait": false, "questions": []any{map[string]any{"question": "Continue the rollout?", "recommend": tc.rec, "options": []map[string]string{{"label": "Proceed"}, {"label": "Pause"}}}}}
			raw, _ := json.Marshal(map[string]any{"name": "ask_user", "session_id": "conv1", "assistant": true, "args": args, "client_schema_hash": tc.hash})
			out, handled, err := f.svc.NodeRequest(t.Context(), "server", "mcp.call", raw)
			result, ok := out.(proto.ToolResult)
			if err != nil || !handled || !ok {
				t.Fatalf("request failed: %v, handled %v, result %T", err, handled, out)
			}
			if result.IsError == tc.accepted || (result.ErrorKind == toolschema.Outdated) != tc.retry {
				t.Fatalf("kind %q: %s", result.ErrorKind, resultText(result))
			}
			if !tc.accepted && !tc.retry && !strings.Contains(resultText(result), "prior_decision") {
				t.Fatalf("wrong rejection: %s", resultText(result))
			}
		})
	}
}
