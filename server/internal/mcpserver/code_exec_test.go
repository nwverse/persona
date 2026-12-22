package mcpserver

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/toolfold"
)

func TestCodeExecGroupAndKeywords(t *testing.T) {
	if g := foldGroup(codeExecTool); g != "code" {
		t.Fatalf("code_exec group = %q, want code", g)
	}
	e := codeExecEntry()
	if e.Group() != "code" || e.Name() != "code_exec" {
		t.Fatalf("bad entry: %s/%s", e.Name(), e.Group())
	}
	// The localized triggers must recall the tool via the pure search ranking.
	for _, q := range []string{"跨项目聚合统计", "批量查询去重", "aggregate dedupe"} {
		got := toolfold.Search([]toolfold.Entry{e}, q, nil, 5)
		if len(got) != 1 || got[0].Name() != codeExecTool {
			t.Fatalf("query %q did not recall code_exec: %+v", q, got)
		}
	}
}

func TestCodeExecUsageInstructionSelectionRule(t *testing.T) {
	for _, want := range []string{"code_exec", "3 or more", "1-2", "approval"} {
		if !strings.Contains(codeExecUsageInstruction, want) {
			t.Fatalf("usage instruction missing %q: %s", want, codeExecUsageInstruction)
		}
	}
}

func TestCodeExecToolDefinitionFromPrompt(t *testing.T) {
	def := codeExecToolDef()
	if def["name"] != codeExecTool {
		t.Fatalf("name = %v", def["name"])
	}
	desc, _ := def["description"].(string)
	if !strings.Contains(desc, "read-only") || !strings.Contains(desc, "code_exec") {
		t.Fatalf("description missing read-only boundary: %.200s", desc)
	}
	if _, ok := def["inputSchema"]; !ok {
		t.Fatal("input schema missing")
	}
}
