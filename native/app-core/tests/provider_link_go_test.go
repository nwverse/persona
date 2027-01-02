// Loaded via go test -overlay in the manager's models package. Only synthetic
// link text crosses this test boundary. Include draft notes even when not pinned.
package models

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNativeProviderLinkReader(t *testing.T) {
	dir := os.Getenv("PERSONA_CONTRACT_TRACE")
	data, err := os.ReadFile(filepath.Join(dir, "requests.json"))
	if err != nil {
		t.Fatal(err)
	}
	var trace struct{ Links []struct{ Text string } }
	if err := json.Unmarshal(data, &trace); err != nil {
		t.Fatal(err)
	}
	var results []linkCase
	for _, input := range trace.Links {
		res := parsePaste(input.Text)
		text := strings.TrimSpace(strings.TrimPrefix(input.Text, "\uFEFF"))
		if _, recognized := parseLink(text); recognized != (res.Format == "link") {
			t.Fatalf("carrier and general paste readers disagree at %d", len(results))
		}
		out := linkCaseOf(res, linkCase{})
		for i, draft := range res.Drafts {
			if len(draft.Notes) > 0 {
				out.Drafts[i].Notes = &draft.Notes
			}
		}
		results = append(results, out)
	}
	encoded, err := json.Marshal(results)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "links.json"), encoded, 0600); err != nil {
		t.Fatal(err)
	}
}
