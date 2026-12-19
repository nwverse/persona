package integration_test

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestFirstTurnCatalogKeepsKBSearch covers the owner-side first tools/list for a Space cwd and
// a synthetic Lark-topic session ID. The ID is not a persisted Lark conversation binding, so
// this verifies the ordinary owner catalog path rather than guest/topic identity resolution.
// The Lark visitor allowlist and the over-budget eager-loading case have focused tests in
// assistant/larkxdm and toolfold. A discovery failure that returns no catalog is not simulated
// here because that path intentionally has no tools to inspect.
func TestFirstTurnCatalogKeepsKBSearch(t *testing.T) {
	for _, tc := range []struct {
		name      string
		session   string
		callerCwd string
	}{
		{name: "space", session: "space-first-turn", callerCwd: filepath.Join(t.TempDir(), ".persona", "tracks", "qa-kb")},
		{name: "lark-topic", session: "lark-topic-first-turn"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub := newBatchTestHub("en", false)
			store := &platformtest.MemStore{}
			s := assistant.New(assistant.Options{
				Hub: hub, Devices: devices.New(devices.Options{}),
				Store: func() assistant.Store { return store }, Modules: []modapi.Module{},
			})
			params := map[string]any{
				"session_id": tc.session,
				"assistant":  true,
			}
			if tc.callerCwd != "" {
				params["caller_cwd"] = tc.callerCwd
			}
			raw, err := json.Marshal(params)
			if err != nil {
				t.Fatal(err)
			}
			out, handled, err := s.NodeRequest(t.Context(), "server", assistantwire.NodeMCPTools, raw)
			if err != nil || !handled {
				t.Fatalf("discovery: handled=%v, %v", handled, err)
			}
			body, err := json.Marshal(out)
			if err != nil {
				t.Fatal(err)
			}
			var reply assistantwire.MCPToolsReply
			if err := json.Unmarshal(body, &reply); err != nil {
				t.Fatal(err)
			}
			var kb *proto.Tool
			for i := range reply.Tools {
				if reply.Tools[i].Name == "kb_search" {
					kb = &reply.Tools[i]
					break
				}
			}
			if kb == nil {
				t.Fatalf("first-turn catalog omitted kb_search (%d tools, error=%+v)", len(reply.Tools), reply.Error)
			}
			if kb.DeferLoading {
				t.Fatalf("kb_search was deferred out of the first-turn surface: %+v", kb)
			}
			if len(kb.InputSchema) == 0 {
				t.Fatal("kb_search was listed without its input schema")
			}
		})
	}
}
