package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/mcpdedup"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestCodeWriteDenialReasonExplainsModeAndUnsupportedTool(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t, newFakeHub().withMachine())
	if err := s.SaveCodeMode(ctx, assistantwire.CodeModeLevelOff, assistantwire.CodeModeLevelWrite); err != nil {
		t.Fatal(err)
	}

	decode := func(name string) mcpdedup.Request {
		t.Helper()
		raw, err := json.Marshal(map[string]any{
			"session_id": "s1", "op_id": "op-1", "name": name,
			"assistant": true, "code_write_hash": "1234567890abcdef",
		})
		if err != nil {
			t.Fatal(err)
		}
		req, err := mcpdedup.DecodeRequest(raw)
		if err != nil {
			t.Fatal(err)
		}
		return req
	}

	if got := s.codeWriteDenialReason(ctx, "server", decode("owner_action_prepare")); got != "" {
		t.Fatalf("plan preparation must stay allowed, got %q", got)
	}

	if err := s.SaveCodeMode(ctx, assistantwire.CodeModeLevelWrite, assistantwire.CodeModeLevelRead); err != nil {
		t.Fatal(err)
	}
	reason := s.codeWriteDenialReason(ctx, "server", decode("task_update"))
	if !strings.Contains(reason, `"read"`) || !strings.Contains(reason, "requestWrite") {
		t.Fatalf("read-mode reason should name the mode and entry point: %q", reason)
	}

	if err := s.SaveCodeMode(ctx, assistantwire.CodeModeLevelRead, assistantwire.CodeModeLevelWrite); err != nil {
		t.Fatal(err)
	}
	reason = s.codeWriteDenialReason(ctx, "server", decode("kb_update"))
	for _, want := range []string{"kb_update", "not supported for Code Mode writes", "tool-search/dispatch"} {
		if !strings.Contains(reason, want) {
			t.Fatalf("reason %q missing %q", reason, want)
		}
	}
}
