package nodekit

import (
	"slices"
	"testing"
)

func TestVisitorIsolationHelpers(t *testing.T) {
	if args := VisitorSettingArgs(); !slices.Equal(args, []string{"--setting-sources", ""}) {
		t.Fatalf("VisitorSettingArgs = %v", args)
	}

	// Hook allowlist: only Persona MCP tools pass; built-ins and third-party MCPs are denied.
	for _, allowed := range []string{"mcp__persona__kb_search", "mcp__persona__persona_tool_call"} {
		if !VisitorHookAllowsTool(allowed) {
			t.Errorf("VisitorHookAllowsTool(%q) = false, want true", allowed)
		}
	}
	for _, denied := range []string{"", "Bash", "PowerShell", "Read", "Write", "Edit", "Glob", "Grep", "Agent", "Skill", "WebFetch", "WebSearch", "ExitPlanMode", "mcp__owner_secret__read"} {
		if VisitorHookAllowsTool(denied) {
			t.Errorf("VisitorHookAllowsTool(%q) = true, want false", denied)
		}
	}
}
