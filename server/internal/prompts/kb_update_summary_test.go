package prompts

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// kb_update says that summary replaces and locks the page, how to confirm or unlock it, and where progress goes
// instead: with two bare strings a one-turn recap went into summary and wiped the page (#52592). It also keeps the
// server-enforced schema constraints and Merge/unmerge alone hint intact within the prompt size budget.
func TestKBUpdateExplainsSummaryAndLog(t *testing.T) {
	tool := Tool("kb_update")
	for _, want := range []string{"summary replaces/locks page", "confirm_shrink", "log=progress", "Merge/unmerge alone.", "policy=auto unlocks"} {
		if !strings.Contains(tool.Description, want) {
			t.Errorf("kb_update does not say %q: %s", want, tool.Description)
		}
	}
	var schema struct {
		Properties map[string]struct {
			Type        string   `json:"type"`
			Enum        []string `json:"enum"`
			Description string   `json:"description"`
			MaxItems    int      `json:"maxItems"`
			Properties  map[string]struct {
				Type   string `json:"type"`
				Format string `json:"format"`
			} `json:"properties"`
			Items *struct {
				Required []string `json:"required"`
			} `json:"items"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
		t.Fatal(err)
	}
	if schema.Properties["confirm_shrink"].Type != "boolean" || len(schema.Properties["summary_policy"].Enum) != 2 {
		t.Errorf("kb_update cannot confirm a shorter summary or unlock it: %s", tool.InputSchema)
	}
	if got := schema.Properties["ack_timeline_through"].Description; !strings.Contains(got, "; with ack_timeline_hash") {
		t.Errorf("ack_timeline_through.description = %q, want '; with ack_timeline_hash'", got)
	}
	if got := schema.Properties["milestone"].Properties["target"].Format; got != "date" {
		t.Errorf("milestone.target.format = %q, want 'date'", got)
	}
	if got := schema.Properties["source_urls"].Description; got != "replace" {
		t.Errorf("source_urls.description = %q, want 'replace'", got)
	}
	retire := schema.Properties["retire_memory"]
	if retire.MaxItems != 10 || retire.Items == nil || !slices.Contains(retire.Items.Required, "id") {
		t.Errorf("retire_memory lost maxItems=10 or required=['id']: %s", tool.InputSchema)
	}
}
