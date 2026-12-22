package nodekit

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestVisitorIsolationHelpers(t *testing.T) {
	if args := VisitorSettingArgs(); !slices.Equal(args, []string{"--setting-sources", ""}) {
		t.Fatalf("VisitorSettingArgs = %v", args)
	}
	s := map[string]any{"autoMemoryDirectory": "/home/owner/.persona/memory"}
	ApplyVisitorIsolation(s, "/home/owner/.persona/assistant", "/home/owner", "/home/owner/.claude-alt", nil)
	if _, has := s["autoMemoryDirectory"]; has {
		t.Fatalf("ApplyVisitorIsolation kept autoMemoryDirectory: %v", s)
	}
	env, _ := s["env"].(map[string]any)
	if env["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] != "1" || env["ENABLE_TOOL_SEARCH"] != "false" {
		t.Fatalf("ApplyVisitorIsolation env = %v", env)
	}
	excludes, _ := s["claudeMdExcludes"].([]string)
	if !slices.Contains(excludes, filepath.Join("/home/owner/.persona/assistant", "CLAUDE.md")) {
		t.Fatalf("ApplyVisitorIsolation did not exclude cwd CLAUDE.md: %v", excludes)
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
