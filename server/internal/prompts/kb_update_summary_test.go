package prompts

import (
	"encoding/json"
	"strings"
	"testing"
)

// kb_update says that summary replaces the page and stops its automatic rewrite, and where progress goes instead: with
// two bare strings a one-turn recap went into summary and wiped the page (#52592).
func TestKBUpdateExplainsSummaryAndLog(t *testing.T) {
	tool := Tool("kb_update")
	for _, want := range []string{"summary replaces page", "locks auto-rewrite", "policy auto unlocks", "progress: log"} {
		if !strings.Contains(tool.Description, want) {
			t.Errorf("kb_update does not say %q: %s", want, tool.Description)
		}
	}
	var schema struct {
		Properties map[string]struct {
			Type string   `json:"type"`
			Enum []string `json:"enum"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
		t.Fatal(err)
	}
	if schema.Properties["confirm_shrink"].Type != "boolean" || len(schema.Properties["summary_policy"].Enum) != 2 {
		t.Errorf("kb_update cannot confirm a shorter summary or unlock it: %s", tool.InputSchema)
	}
}
