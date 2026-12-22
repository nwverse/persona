package assistant

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestReadonlyReportsCatalogSkipsFoldingAndFiltersAllowlist(t *testing.T) {
	ft := newFleetTest(t)
	out := privacyRequest(t, ft.s, "mac", "mcp.tools", map[string]any{
		"session_id": "worker-session", "tool_set": assistantwire.ReadonlyReportsToolSet,
	}).(map[string]any)
	if _, folded := out["folding"]; folded {
		t.Fatalf("readonly report catalog was folded: %+v", out)
	}
	tools, _ := out["tools"].([]proto.Tool)
	seen := map[string]bool{}
	for _, tool := range tools {
		if !assistantwire.IsReadonlyReportTool(tool.Name) || tool.DeferLoading {
			t.Fatalf("readonly catalog exposed unauthorized or deferred tool: %+v", tool)
		}
		seen[tool.Name] = true
	}
	for _, name := range []string{"report_to_supervisor", "todo_decisions", "todo_repositories_get"} {
		if !seen[name] {
			t.Fatalf("readonly catalog missing %s: %+v", name, tools)
		}
	}
}
